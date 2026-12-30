package bot

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"calcnt/internal/food"
	"calcnt/internal/parser"
	"calcnt/internal/store"
	"calcnt/internal/telegram"
	"calcnt/internal/tracker"
)

const (
	owner    = int64(1)
	stranger = int64(2)
)

type sentMessage struct {
	chatID  int64
	text    string
	buttons []telegram.Button
}

type fakeTelegram struct {
	mu      sync.Mutex
	sent    []sentMessage
	polls   []func() ([]telegram.Update, error)
	offsets []int64
	stop    func()
}

func (f *fakeTelegram) Updates(_ context.Context, offset int64) ([]telegram.Update, error) {
	f.offsets = append(f.offsets, offset)
	if len(f.polls) == 0 {
		f.stop()
		return nil, nil
	}

	next := f.polls[0]
	f.polls = f.polls[1:]
	return next()
}

func (f *fakeTelegram) Send(_ context.Context, chatID int64, text string, buttons ...telegram.Button) (telegram.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.sent = append(f.sent, sentMessage{chatID, text, buttons})
	return telegram.Message{ID: int64(1000 + len(f.sent)), Chat: telegram.Chat{ID: chatID}}, nil
}

func (f *fakeTelegram) last() sentMessage { return f.sent[len(f.sent)-1] }

func (f *fakeTelegram) Typing(context.Context, int64) error              { return nil }
func (f *fakeTelegram) Answer(context.Context, string) error             { return nil }
func (f *fakeTelegram) ClearButtons(context.Context, int64, int64) error { return nil }
func (f *fakeTelegram) Download(_ context.Context, id string) ([]byte, error) {
	return []byte(id), nil
}

type fakeParser struct {
	result parser.Result
	err    error
	last   parser.Request
	calls  int
}

func (p *fakeParser) Parse(_ context.Context, req parser.Request) (parser.Result, error) {
	p.calls++
	p.last = req
	return p.result, p.err
}

func setup(t *testing.T) (*Bot, *fakeTelegram, *fakeParser) {
	t.Helper()

	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	p := &fakeParser{result: parser.Result{Changes: []food.Change{
		{Action: food.ActionAdd, Name: "Cheese", EatenGrams: 100, KcalPer100g: 402, ProteinPer100g: 25},
	}}}
	tr, err := tracker.New(db, p, "Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}

	tg := &fakeTelegram{}
	return New(tg, tr, []int64{owner}), tg, p
}

func message(id, from int64, text string) telegram.Message {
	return telegram.Message{ID: id, From: telegram.User{ID: from}, Text: text, Date: time.Now().Unix(),
		Chat: telegram.Chat{ID: from, Type: telegram.ChatPrivate}}
}

func TestFoodReply(t *testing.T) {
	b, tg, _ := setup(t)
	b.onMessage(context.Background(), message(1, owner, "100g cheese"))

	want := "+ Cheese, 100g: ~402 kcal, ~25g protein\n\nToday: 402/1800 kcal (1398 left)\nProtein: 25/100g (75 left)"
	if got := tg.last().text; got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestLabelReplies(t *testing.T) {
	saved := food.Entry{Name: "Солети", WholeGrams: 60, Portion: 1, KcalPer100g: 370, ProteinPer100g: 11.9, Source: food.SourceSaved}
	if got, want := entryText(saved), "Солети, 60g (your label): 222 kcal, 7.1g protein"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	unnamed := tracker.Outcome{Added: []food.Entry{{Name: food.Unnamed, WholeGrams: 60, Portion: 1, Source: food.SourceLabel}}}
	if !strings.Contains(outcomeText(unnamed), nameHint) {
		t.Error("bot doesn't ask for the name")
	}
}

func TestPhotoUsesLargestSizeAndCaption(t *testing.T) {
	b, _, p := setup(t)
	m := message(1, owner, "")
	m.Caption = "50g"
	m.Photo = []telegram.PhotoSize{{FileID: "small", Width: 90, Height: 90}, {FileID: "big", Width: 1280, Height: 960}, {FileID: "mid", Width: 320, Height: 320}}
	b.onMessage(context.Background(), m)

	if string(p.last.Photo) != "big" || p.last.Text != "50g" {
		t.Errorf("parsed photo %q with text %q", p.last.Photo, p.last.Text)
	}
}

func TestWhoAndWhatIsRefused(t *testing.T) {
	album := message(1, owner, "")
	album.MediaGroup, album.Photo = "g1", []telegram.PhotoSize{{FileID: "a"}}
	file := message(1, owner, "")
	file.Document = &struct{}{}

	tests := []struct {
		name string
		msg  telegram.Message
		want string
	}{
		{"stranger", message(1, stranger, "100g cheese"), "your ID: 2"},
		{"album", album, textOneByOne},
		{"file", file, textNoFiles},
		{"sticker", message(1, owner, ""), textUnsupported},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, tg, p := setup(t)
			b.onMessage(context.Background(), tt.msg)
			b.onMessage(context.Background(), tt.msg)

			if !strings.Contains(tg.last().text, tt.want) {
				t.Errorf("reply = %q", tg.last().text)
			}
			if p.calls != 0 {
				t.Error("model was called")
			}
			if tt.name == "album" && len(tg.sent) != 1 {
				t.Errorf("album answered %d times", len(tg.sent))
			}
		})
	}

	b, tg, p := setup(t)
	group := message(1, owner, "100g cheese")
	group.Chat.Type = "group"
	b.onMessage(context.Background(), group)
	if len(tg.sent) != 0 || p.calls != 0 {
		t.Error("group message was handled")
	}
}

func TestDuplicateButtons(t *testing.T) {
	b, tg, p := setup(t)
	ctx := context.Background()
	b.onMessage(ctx, message(1, owner, "100g cheese"))
	p.result.Changes[0].EntryID = 1
	b.onMessage(ctx, message(2, owner, "100g cheese"))

	buttons := tg.last().buttons
	if len(buttons) != 2 {
		t.Fatalf("buttons = %v", buttons)
	}

	chat := message(3, owner, "")
	b.onButton(ctx, telegram.CallbackQuery{From: telegram.User{ID: stranger}, Message: &chat, Data: buttons[0].Data})
	b.onButton(ctx, telegram.CallbackQuery{From: telegram.User{ID: owner}, Message: &chat, Data: buttons[0].Data})
	if !strings.Contains(tg.last().text, "Today: 804/1800") {
		t.Errorf("reply = %q", tg.last().text)
	}

	b.onButton(ctx, telegram.CallbackQuery{From: telegram.User{ID: owner}, Message: &chat, Data: buttons[1].Data})
	if tg.last().text != errorTexts[tracker.ErrNoQuestion] {
		t.Errorf("second press: %q", tg.last().text)
	}
}

func TestFailureIsReportedWithoutDetails(t *testing.T) {
	b, tg, p := setup(t)
	p.err = errors.New("internal detail")
	b.onMessage(context.Background(), message(1, owner, "100g cheese"))

	if tg.last().text != textFailed {
		t.Errorf("reply = %q", tg.last().text)
	}
}

func TestCommands(t *testing.T) {
	tests := map[string]string{
		"/today":              "Nothing logged today.",
		"/undo":               "Nothing logged today.",
		"/target 2000 120":    "0/2000 kcal (2000 left)",
		"/target":             textTargetUsage,
		"/target 0 0":         "Those goals look wrong",
		"/timezone Mars/Base": "I don't know that timezone",
		"/timezone@bot UTC":   "Timezone set to UTC.",
		"/help":               textHelp,
		"/nope":               textUnknownCommand,
	}
	for command, want := range tests {
		b, tg, p := setup(t)
		b.onMessage(context.Background(), message(1, owner, command))
		if !strings.Contains(tg.last().text, want) {
			t.Errorf("%s: reply = %q", command, tg.last().text)
		}
		if p.calls != 0 {
			t.Errorf("%s: model was called", command)
		}
	}
}

func TestRunConfirmsAfterHandling(t *testing.T) {
	b, tg, _ := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	tg.stop = cancel

	mine, other := message(1, owner, "100g cheese"), message(1, stranger, "hi")
	tg.polls = []func() ([]telegram.Update, error){func() ([]telegram.Update, error) {
		return []telegram.Update{{ID: 10, Message: &mine}, {ID: 11, Message: &other}}, nil
	}}
	if err := b.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if len(tg.sent) != 2 || len(tg.offsets) != 2 || tg.offsets[1] != 12 {
		t.Errorf("sent %d, offsets %v", len(tg.sent), tg.offsets)
	}

	tg.polls = []func() ([]telegram.Update, error){func() ([]telegram.Update, error) {
		return nil, &telegram.APIError{Code: 401}
	}}
	if err := b.Run(context.Background()); err == nil {
		t.Error("a rejected token should stop the bot")
	}
}
