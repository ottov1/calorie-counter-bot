// Package bot connects Telegram chats to the tracker.
//
//	Telegram -> bot -> tracker -> parser (agy)
//	                          \-> store  (SQLite)
package bot

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"calcnt/internal/food"
	"calcnt/internal/telegram"
	"calcnt/internal/tracker"
)

const (
	maxParallelUsers = 4
	retryDelay       = 5 * time.Second
	typingInterval   = 4 * time.Second // Telegram hides "typing..." after five
	handleTimeout    = 4 * time.Minute
)

// messenger is the part of the Telegram client the bot needs.
type messenger interface {
	Updates(ctx context.Context, offset int64) ([]telegram.Update, error)
	Send(ctx context.Context, chatID int64, text string, buttons ...telegram.Button) (telegram.Message, error)
	Typing(ctx context.Context, chatID int64) error
	Answer(ctx context.Context, callbackID string) error
	ClearButtons(ctx context.Context, chatID, messageID int64) error
	Download(ctx context.Context, fileID string) ([]byte, error)
}

type Bot struct {
	tg      messenger
	tracker *tracker.Tracker
	allowed map[int64]struct{}
	albums  sync.Map // album IDs already answered
}

func New(tg messenger, t *tracker.Tracker, allowed []int64) *Bot {
	b := &Bot{tg: tg, tracker: t, allowed: map[int64]struct{}{}}
	for _, id := range allowed {
		b.allowed[id] = struct{}{}
	}

	return b
}

// Run polls until ctx ends or the token is rejected.
//
// A batch is confirmed only after it was handled, by the next poll. If the bot
// dies in between, Telegram sends it again and the store skips what was saved.
func (b *Bot) Run(ctx context.Context) error {
	var offset int64

	for ctx.Err() == nil {
		updates, err := b.tg.Updates(ctx, offset)
		if err != nil {
			if isFatal(err) {
				return err
			}
			if ctx.Err() == nil {
				slog.Warn("polling failed, retrying", "err", err)
			}
			sleep(ctx, retryDelay)
			continue
		}

		b.handleBatch(ctx, updates)
		for _, u := range updates {
			offset = max(offset, u.ID+1)
		}
	}

	return nil
}

func isFatal(err error) bool {
	var api *telegram.APIError
	return errors.As(err, &api) && (api.Code == http.StatusUnauthorized || api.Code == http.StatusNotFound)
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// handleBatch works on users in parallel, but keeps each user's messages in order.
func (b *Bot) handleBatch(ctx context.Context, updates []telegram.Update) {
	byUser := map[int64][]telegram.Update{}
	for _, u := range updates {
		id := sender(u)
		byUser[id] = append(byUser[id], u)
	}

	var wg sync.WaitGroup
	slots := make(chan struct{}, maxParallelUsers)

	for _, queue := range byUser {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			for _, u := range queue {
				b.handle(ctx, u)
			}
		})
	}

	wg.Wait()
}

func sender(u telegram.Update) int64 {
	switch {
	case u.Message != nil:
		return u.Message.From.ID
	case u.Edited != nil:
		return u.Edited.From.ID
	case u.Callback != nil:
		return u.Callback.From.ID
	}

	return 0
}

func (b *Bot) handle(ctx context.Context, u telegram.Update) {
	ctx, cancel := context.WithTimeout(ctx, handleTimeout)
	defer cancel()

	switch {
	case u.Message != nil:
		b.onMessage(ctx, *u.Message)
	case u.Edited != nil:
		b.onEdit(ctx, *u.Edited)
	case u.Callback != nil:
		b.onButton(ctx, *u.Callback)
	}
}

func (b *Bot) onMessage(ctx context.Context, m telegram.Message) {
	if m.Chat.Type != telegram.ChatPrivate {
		return
	}
	if !b.isAllowed(m.From.ID) {
		b.send(ctx, m.Chat.ID, strangerText(m.From.ID))
		return
	}

	if name, args, ok := parseCommand(m.Text); ok {
		b.onCommand(ctx, m, name, args)
		return
	}

	if problem := b.unsupported(m); problem != "" {
		b.send(ctx, m.Chat.ID, problem)
		return
	}
	if isAlbum(m) || (m.Text == "" && len(m.Photo) == 0) {
		return
	}

	b.onFood(ctx, m)
}

func (b *Bot) isAllowed(userID int64) bool {
	_, ok := b.allowed[userID]
	return ok
}

func isAlbum(m telegram.Message) bool { return m.MediaGroup != "" }

// unsupported explains what to send instead, or returns "".
func (b *Bot) unsupported(m telegram.Message) string {
	if isAlbum(m) {
		// An album arrives as separate messages; answer only the first.
		if _, answered := b.albums.LoadOrStore(m.MediaGroup, struct{}{}); answered {
			return ""
		}
		return textOneByOne
	}

	// Files keep their GPS data, photos don't.
	if m.Document != nil {
		return textNoFiles
	}
	if m.Text == "" && len(m.Photo) == 0 {
		return textUnsupported
	}

	return ""
}

func (b *Bot) onFood(ctx context.Context, m telegram.Message) {
	stop := b.showTyping(ctx, m.Chat.ID)
	defer stop()

	msg := tracker.Message{UserID: m.From.ID, Ref: refOf(m), SentAt: m.SentAt(), Text: m.Text}
	if m.ReplyTo != nil {
		msg.ReplyTo = &food.MessageRef{ChatID: m.Chat.ID, MessageID: m.ReplyTo.ID}
	}

	if len(m.Photo) > 0 {
		photo, err := b.tg.Download(ctx, largest(m.Photo).FileID)
		if err != nil {
			b.fail(ctx, m.Chat.ID, err)
			return
		}
		msg.Photo, msg.Text = photo, m.Caption
	}

	out, err := b.tracker.Handle(ctx, msg)
	if err != nil {
		b.fail(ctx, m.Chat.ID, err)
		return
	}

	b.report(ctx, m.Chat.ID, out)
}

func refOf(m telegram.Message) food.MessageRef {
	return food.MessageRef{ChatID: m.Chat.ID, MessageID: m.ID}
}

func largest(sizes []telegram.PhotoSize) telegram.PhotoSize {
	best := sizes[0]
	for _, s := range sizes {
		if s.Width*s.Height > best.Width*best.Height {
			best = s
		}
	}

	return best
}

// onEdit covers users who fix a typo in place: that would silently change nothing.
func (b *Bot) onEdit(ctx context.Context, m telegram.Message) {
	if m.Chat.Type == telegram.ChatPrivate && b.isAllowed(m.From.ID) {
		b.send(ctx, m.Chat.ID, textNoEdits)
	}
}

func (b *Bot) onButton(ctx context.Context, q telegram.CallbackQuery) {
	if err := b.tg.Answer(ctx, q.ID); err != nil {
		slog.Warn("button not acknowledged", "err", err)
	}
	if q.Message == nil || !b.isAllowed(q.From.ID) {
		return
	}

	chatID := q.Message.Chat.ID
	choice, pendingID, ok := decodeChoice(q.Data)
	if !ok {
		return
	}

	out, err := b.tracker.Choose(ctx, q.From.ID, pendingID, choice, time.Now())
	if clearErr := b.tg.ClearButtons(ctx, chatID, q.Message.ID); clearErr != nil {
		slog.Warn("buttons not removed", "err", clearErr)
	}
	if err != nil {
		b.fail(ctx, chatID, err)
		return
	}

	b.report(ctx, chatID, out)
}

// report posts the result and lets later replies to it target its entries.
func (b *Bot) report(ctx context.Context, chatID int64, out tracker.Outcome) {
	sent, ok := b.send(ctx, chatID, outcomeText(out), choiceButtons(out.ChoiceID)...)
	if !ok {
		return
	}

	entries := append(out.Added, out.Edited...)
	if err := b.tracker.Link(ctx, refOf(sent), entries); err != nil {
		slog.Error("reply not linked to entries", "err", err)
	}
}

// fail tells the user what went wrong. Details only go to the log.
func (b *Bot) fail(ctx context.Context, chatID int64, err error) {
	// Shutting down: Telegram will deliver the message again after the restart.
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, tracker.ErrProcessed) {
		return
	}

	text, known := errorTexts[rootOf(err)]
	if !known {
		slog.Error("message failed", "err", err)
		text = textFailed
	}

	// The request may have timed out; the apology still has to get through.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), retryDelay)
	defer cancel()
	b.send(ctx, chatID, text)
}

func (b *Bot) send(ctx context.Context, chatID int64, text string, buttons ...telegram.Button) (telegram.Message, bool) {
	sent, err := b.tg.Send(ctx, chatID, text, buttons...)
	if err != nil {
		slog.Error("reply not sent", "err", err)
		return sent, false
	}

	return sent, true
}

// showTyping keeps "typing..." visible until stop is called.
func (b *Bot) showTyping(ctx context.Context, chatID int64) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)

	go func() {
		for ctx.Err() == nil {
			if err := b.tg.Typing(ctx, chatID); err != nil && ctx.Err() == nil {
				slog.Warn("typing not shown", "err", err)
			}
			sleep(ctx, typingInterval)
		}
	}()

	return cancel
}
