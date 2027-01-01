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
	chatID int64
	text   string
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

func (f *fakeTelegram) Send(_ context.Context, chatID int64, text string) (telegram.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.sent = append(f.sent, sentMessage{chatID, text})
	return telegram.Message{ID: int64(1000 + len(f.sent)), Chat: telegram.Chat{ID: chatID}}, nil
}

func (f *fakeTelegram) last() sentMessage { return f.sent[len(f.sent)-1] }

func (f *fakeTelegram) Typing(context.Context, int64) error { return nil }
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

	want := "+ 1. Cheese, 100g: ~402 kcal, ~25g protein\n\nToday: 402/1800 kcal (1398 left)\nProtein: 25/100g (75 left)"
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
		"/delete":             textDeleteUsage,
		"/delete cheese":      textDeleteUsage,
		"/delete 1":           "That number is not in the list",
		"/labels":             textNoLabels,
		"/forget":             textForgetUsage,
		"/forget cheese":      textForgetUsage,
		"/forget 1":           "That number is not in the list",
		"/target 2000 120":    "0/2000 kcal (2000 left)",
		"/target":             textTargetUsage,
		"/target 0 0":         "Those goals look wrong",
		"/timezone Mars/Base": "I don't know that timezone",
		"/timezone@bot UTC":   "Timezone set to UTC.",
		"/weight":             textNoWeight,
		"/weight 78,3 kg":     "Weight: 78.3 kg.",
		"/weight 7":           "That weight looks wrong",
		"/weight nan":         "That weight looks wrong",
		"/weight heavy":       textWeightUsage,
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

func TestNumberedList(t *testing.T) {
	b, tg, _ := setup(t)
	ctx := context.Background()
	b.onMessage(ctx, message(1, owner, "100g cheese"))
	b.onMessage(ctx, message(2, owner, "100g cheese"))

	const line = "Cheese, 100g: ~402 kcal, ~25g protein\n"
	b.onMessage(ctx, message(3, owner, "/today"))
	if want := "1. " + line + "2. " + line; !strings.HasPrefix(tg.last().text, want) {
		t.Errorf("list = %q", tg.last().text)
	}

	b.onMessage(ctx, message(4, owner, "/delete 2"))
	if want := "− Cheese removed\n\n1. " + line + "\nToday: 402/"; !strings.HasPrefix(tg.last().text, want) {
		t.Errorf("after delete = %q", tg.last().text)
	}
}

func TestNumbersMatchToday(t *testing.T) {
	b, tg, p := setup(t)
	ctx := context.Background()
	b.onMessage(ctx, message(1, owner, "100g cheese"))
	b.onMessage(ctx, message(2, owner, "100g cheese"))
	if want := "+ 2. Cheese, 100g"; !strings.HasPrefix(tg.last().text, want) {
		t.Errorf("after add = %q", tg.last().text)
	}

	b.onMessage(ctx, message(3, owner, "100g cheese"))
	p.result.Changes = []food.Change{{Action: food.ActionEdit, EntryID: p.last.Entries[1].ID, Portion: 0.5}}
	b.onMessage(ctx, message(4, owner, "2 half"))
	if want := "✎ 2. Cheese, 50g"; !strings.HasPrefix(tg.last().text, want) {
		t.Errorf("after edit = %q", tg.last().text)
	}

	// The first one goes, so the edited one moves up. The new list shows it.
	p.result.Changes = []food.Change{{Action: food.ActionDelete, EntryID: p.last.Entries[0].ID}}
	b.onMessage(ctx, message(5, owner, "delete the first"))
	if want := "− Cheese removed\n\n1. Cheese, 50g"; !strings.HasPrefix(tg.last().text, want) {
		t.Errorf("after delete = %q", tg.last().text)
	}

	p.result.Changes = []food.Change{{Action: food.ActionEdit, EntryID: p.last.Entries[1].ID, Portion: 0.25}}
	b.onMessage(ctx, message(6, owner, "1 quarter"))
	if want := "✎ 1. Cheese, 25g"; !strings.HasPrefix(tg.last().text, want) {
		t.Errorf("after moving up = %q", tg.last().text)
	}
}

func TestMealTotal(t *testing.T) {
	label := food.Entry{ID: 1, Name: "Солети", WholeGrams: 100, Portion: 1, KcalPer100g: 370, ProteinPer100g: 12, Source: food.SourceSaved}
	guess := food.Entry{ID: 2, Name: "Cheese", WholeGrams: 50, Portion: 1, KcalPer100g: 400, ProteinPer100g: 25, Source: food.SourceEstimate}

	tests := []struct {
		name  string
		added []food.Entry
		want  string
	}{
		{"one", []food.Entry{guess}, ""},
		{"labels only", []food.Entry{label, label}, "\n= 740 kcal, 24g protein\n"},
		{"with an estimate", []food.Entry{guess, label}, "\n= ~570 kcal, ~24g protein\n"},
	}
	for _, tt := range tests {
		got := outcomeText(tracker.Outcome{Added: tt.added, Day: tracker.Day{Entries: tt.added}})
		if tt.want == "" && strings.Contains(got, "= ") || !strings.Contains(got, tt.want) {
			t.Errorf("%s: %q", tt.name, got)
		}
	}
}

func TestAmountHint(t *testing.T) {
	old, stated, guessed := food.Entry{ID: 1}, food.Entry{ID: 2}, food.Entry{ID: 3, Assumed: "1 glass"}
	day := tracker.Day{Entries: []food.Entry{old, stated, guessed}}

	tests := []struct {
		name  string
		added []food.Entry
		want  string
	}{
		{"stated", []food.Entry{stated}, ""},
		{"guessed", []food.Entry{guessed}, fixHint},
		{"one of several", []food.Entry{stated, guessed}, `Wrong amount? Write e.g. "3 half" or "3: 300g".`},
	}
	for _, tt := range tests {
		if got := amountHint(tracker.Outcome{Added: tt.added, Day: day}); got != tt.want {
			t.Errorf("%s: %q", tt.name, got)
		}
	}
}

func TestReplyToOwnMessage(t *testing.T) {
	b, _, p := setup(t)
	meal := message(1, owner, "100g cheese")
	b.onMessage(context.Background(), meal)

	fix := message(2, owner, "half")
	fix.ReplyTo = &meal
	b.onMessage(context.Background(), fix)
	if len(p.last.ReplyTo) != 1 || p.last.ReplyTo[0] != p.last.Entries[0].ID {
		t.Errorf("reply targets = %v", p.last.ReplyTo)
	}
}

func TestTrendText(t *testing.T) {
	change := -0.4
	tr := &tracker.Trend{Latest: food.Weight{Day: "2026-12-30", Kg: 78.3}, LatestToday: true, WeekKg: 78.62, WeekChange: &change,
		WeighIns: 20, Days: 27, FoodDays: 19, Burn: &tracker.Burn{Intake: 1840, Kcal: 2283, Margin: 148}}
	want := "Today: 78.3 kg\n7-day average: 78.6 kg (-0.4 vs the week before)\n\n" +
		"Eaten: 1840 kcal/day (19 days logged)\nEstimated burn: ~2280 kcal/day (±150)"
	if got := trendText(tr); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}

	tr = &tracker.Trend{Latest: food.Weight{Day: "2026-12-20", Kg: 78}, WeighIns: 2, Days: 1, FoodDays: 1}
	want = "2026-12-20: 78.0 kg\n\nTo estimate your daily burn I need:\n• weigh-ins: 2 of 8\n• days between first and last: 1 of 14\n• days with food logged: 1 of 10"
	if got := trendText(tr); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestLabelList(t *testing.T) {
	b, tg, p := setup(t)
	p.result.Changes[0].Source = food.SourceLabel
	m := message(1, owner, "")
	m.Photo = []telegram.PhotoSize{{FileID: "label"}}
	b.onMessage(context.Background(), m)

	b.onMessage(context.Background(), message(2, owner, "/labels"))
	if want := "Remembered labels, per 100g:\n1. Cheese: 402 kcal, 25g protein"; tg.last().text != want {
		t.Errorf("labels = %q", tg.last().text)
	}

	b.onMessage(context.Background(), message(3, owner, "/undo"))
	if want := "− Cheese removed (label kept, see /labels)\n"; !strings.HasPrefix(tg.last().text, want) {
		t.Errorf("undo = %q", tg.last().text)
	}

	b.onMessage(context.Background(), message(4, owner, "/forget 1"))
	if want := "− Cheese label forgotten\n\n" + textNoLabels; tg.last().text != want {
		t.Errorf("forget = %q", tg.last().text)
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
