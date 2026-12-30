package parser

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	runTimeout     = 90 * time.Second
	cleanupTimeout = 10 * time.Second
	killGrace      = 3 * time.Second

	maxEventBytes  = 8 << 20
	maxStderrChars = 300

	eventInit     = "init"
	eventResult   = "result"
	statusSuccess = "SUCCESS"

	secretEnvPrefix = "TELEGRAM_"
)

var errNoOutput = errors.New("agy returned no structured output")

// The ID becomes part of a path that gets deleted, so accept nothing but a UUID.
var conversationID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// agy drives the Antigravity command line tool.
type agy struct {
	binary string
	home   string
	model  string
	dir    string
}

// event is one line of agy's stream-json output.
type event struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	Result         struct {
		Status           string          `json:"status"`
		Error            string          `json:"error"`
		StructuredOutput json.RawMessage `json:"structured_output"`
	} `json:"result"`
}

// run sends one prompt and returns the model's structured output.
func (a agy) run(ctx context.Context, agent, prompt, schema string) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()

	cmd := a.command(ctx, "--agent", agent, "--model", a.model,
		"--sandbox", "--disable-slash-commands", "--log-file", os.DevNull,
		"--output-format", "stream-json", "--json-schema", schema, "-p", prompt)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start agy: %w", err)
	}

	id, result, readErr := readEvents(stdout)
	waitErr := cmd.Wait()
	a.forget(ctx, id)

	if err := errors.Join(readErr, waitErr, ctx.Err()); err != nil {
		return nil, fmt.Errorf("agy: %w: %s", err, tail(stderr.String()))
	}
	if result.Result.Status != statusSuccess {
		return nil, fmt.Errorf("agy: status %q: %s", result.Result.Status, tail(result.Result.Error))
	}
	if out := result.Result.StructuredOutput; len(out) > 0 && string(out) != "null" {
		return out, nil
	}

	return nil, errNoOutput
}

func (a agy) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, a.binary, args...)
	cmd.Dir = a.dir
	cmd.WaitDelay = killGrace

	// agy has no business knowing the bot token.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, secretEnvPrefix) {
			cmd.Env = append(cmd.Env, kv)
		}
	}

	return cmd
}

// readEvents reads the stream to the end. The ID comes first, so it is known
// even if the run is cut short.
func readEvents(r io.Reader) (id string, result event, err error) {
	lines := bufio.NewScanner(r)
	lines.Buffer(nil, maxEventBytes)

	for lines.Scan() {
		var e event
		if json.Unmarshal(lines.Bytes(), &e) != nil {
			continue // not an event, e.g. an update notice
		}

		switch e.Event {
		case eventInit:
			id = e.ConversationID
		case eventResult:
			result = e
		}
	}

	return id, result, lines.Err()
}

// forget deletes agy's record of the conversation.
//
// "conversations clean" removes the transcript but leaves brain/<id> behind,
// which contains a copy of the photo. Both have to go.
func (a agy) forget(ctx context.Context, id string) {
	if !conversationID.MatchString(id) {
		slog.Warn("agy gave no conversation ID, its copy may remain")
		return
	}

	// Clean up even when the request was canceled.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	cleanErr := a.command(ctx, "conversations", "clean", "--yes", id).Run()
	removeErr := os.RemoveAll(filepath.Join(a.home, "brain", id))
	if err := errors.Join(cleanErr, removeErr); err != nil {
		slog.Error("agy conversation not deleted", "id", id, "err", err)
	}
}

func tail(s string) string {
	s = strings.TrimSpace(s)
	return s[max(0, len(s)-maxStderrChars):]
}
