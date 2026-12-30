package parser

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	testID = "11111111-2222-3333-4444-555555555555"
	okJSON = `{"changes":[{"action":"add","name":"Cheese","eaten_grams":100}],"answer":"no_question"}`
)

// fakeAgy is a shell script that behaves like agy: it keeps a photo copy under
// brain/<id>, logs its arguments and prints the given events.
func fakeAgy(t *testing.T, body string) (*Parser, string) {
	t.Helper()

	home := t.TempDir()
	script := `#!/bin/sh
echo "$@" >> "$FAKE_HOME/args"
env >> "$FAKE_HOME/env"
[ "$1" = conversations ] && exit 0
mkdir -p "$FAKE_HOME/brain/` + testID + `" && touch "$FAKE_HOME/brain/` + testID + `/photo.jpg"
echo '{"event":"init","conversation_id":"` + testID + `"}'
` + body

	bin := filepath.Join(home, "agy")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_HOME", home)
	t.Setenv("TELEGRAM_BOT_TOKEN", "s3cret")

	p, err := New(Config{Binary: bin, Home: home, Model: "m", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	return p, home
}

func resultEvent(output string) string {
	return `echo '{"event":"result","result":{"status":"SUCCESS","structured_output":` + output + `}}'` + "\n"
}

func read(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func wantNoTraces(t *testing.T, p *Parser, home string) {
	t.Helper()

	for _, dir := range []string{filepath.Join(home, "brain"), filepath.Join(p.dir, photoDir)} {
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) > 0 {
			t.Errorf("%s still contains %v", dir, files)
		}
	}
}

func TestParseLeavesNoTraces(t *testing.T) {
	p, home := fakeAgy(t, resultEvent(okJSON))

	res, err := p.Parse(context.Background(), Request{Text: "see @/etc/passwd", Photo: []byte("jpeg")})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Changes) != 1 || res.Changes[0].Name != "Cheese" {
		t.Fatalf("result = %+v", res)
	}

	wantNoTraces(t, p, home)
	args := read(t, filepath.Join(home, "args"))
	if strings.Contains(args, "@/etc") {
		t.Error("chat text can attach files through @")
	}
	if !strings.Contains(args, "conversations clean --yes "+testID) {
		t.Error("conversation not cleaned")
	}
	if strings.Contains(read(t, filepath.Join(home, "env")), "s3cret") {
		t.Error("agy can see the bot token")
	}
}

func TestTimeoutLeavesNoTraces(t *testing.T) {
	p, home := fakeAgy(t, "exec sleep 30\n")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	if _, err := p.Parse(ctx, Request{Text: "x", Photo: []byte("jpeg")}); err == nil {
		t.Fatal("want an error")
	}
	wantNoTraces(t, p, home)
}

func TestProseIsRetriedOnce(t *testing.T) {
	p, home := fakeAgy(t, `if [ -e "$FAKE_HOME/second" ]; then `+strings.TrimSpace(resultEvent(okJSON))+`
else touch "$FAKE_HOME/second"; echo '{"event":"result","result":{"status":"SUCCESS","response":"Sure!"}}'; fi
`)

	if _, err := p.Parse(context.Background(), Request{Text: "x"}); err != nil {
		t.Fatal(err)
	}
	wantNoTraces(t, p, home)
}

func TestFailedRun(t *testing.T) {
	for name, body := range map[string]string{
		"exit code":  "echo 'not signed in' >&2; exit 1\n",
		"bad status": `echo '{"event":"result","result":{"status":"ERROR","error":"quota"}}'` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := fakeAgy(t, body)
			if _, err := p.Parse(context.Background(), Request{Text: "x"}); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}
