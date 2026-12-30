// Package telegram is a small driver for the Telegram Bot API.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	defaultBaseURL = "https://api.telegram.org"

	pollTimeout    = 50 * time.Second // Telegram holds the request until something arrives
	requestTimeout = pollTimeout + 15*time.Second

	maxPhotoBytes    = 20 << 20 // Telegram's own download limit
	maxResponseBytes = 10 << 20

	actionTyping = "typing"
)

// Client calls the Bot API with one bot's token.
type Client struct {
	http    *http.Client
	baseURL string
	token   string
}

func New(token string) *Client {
	return &Client{http: &http.Client{Timeout: requestTimeout}, baseURL: defaultBaseURL, token: token}
}

// APIError is a request Telegram refused.
type APIError struct {
	Code        int
	Description string
}

func (e *APIError) Error() string { return fmt.Sprintf("telegram: %d %s", e.Code, e.Description) }

type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

type ChatType string

const ChatPrivate ChatType = "private"

type Chat struct {
	ID   int64    `json:"id"`
	Type ChatType `json:"type"`
}

type PhotoSize struct {
	FileID string `json:"file_id"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type Message struct {
	ID         int64       `json:"message_id"`
	From       User        `json:"from"`
	Chat       Chat        `json:"chat"`
	Date       int64       `json:"date"`
	Text       string      `json:"text"`
	Caption    string      `json:"caption"`
	Photo      []PhotoSize `json:"photo"`
	Document   *struct{}   `json:"document"`
	MediaGroup string      `json:"media_group_id"`
	ReplyTo    *Message    `json:"reply_to_message"`
}

// SentAt is when the user sent the message, not when it was fetched.
func (m Message) SentAt() time.Time { return time.Unix(m.Date, 0) }

type CallbackQuery struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message"`
	Data    string   `json:"data"`
}

type Update struct {
	ID       int64          `json:"update_id"`
	Message  *Message       `json:"message"`
	Edited   *Message       `json:"edited_message"`
	Callback *CallbackQuery `json:"callback_query"`
}

type Button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

type keyboard struct {
	Rows [][]Button `json:"inline_keyboard"`
}

// Me returns the bot's own account and so checks the token.
func (c *Client) Me(ctx context.Context) (User, error) {
	var u User
	err := c.call(ctx, "getMe", nil, &u)

	return u, err
}

// Updates waits for new updates. Asking for offset N confirms all before N.
func (c *Client) Updates(ctx context.Context, offset int64) ([]Update, error) {
	var updates []Update
	err := c.call(ctx, "getUpdates", map[string]any{
		"offset":          offset,
		"timeout":         int(pollTimeout.Seconds()),
		"allowed_updates": []string{"message", "edited_message", "callback_query"},
	}, &updates)

	return updates, err
}

// Send posts plain text, with an optional row of buttons.
func (c *Client) Send(ctx context.Context, chatID int64, text string, buttons ...Button) (Message, error) {
	params := map[string]any{"chat_id": chatID, "text": text}
	if len(buttons) > 0 {
		params["reply_markup"] = keyboard{Rows: [][]Button{buttons}}
	}

	var m Message
	err := c.call(ctx, "sendMessage", params, &m)

	return m, err
}

// Typing shows "typing..." for about five seconds.
func (c *Client) Typing(ctx context.Context, chatID int64) error {
	return c.call(ctx, "sendChatAction", map[string]any{"chat_id": chatID, "action": actionTyping}, nil)
}

// Answer stops the spinner on a pressed button.
func (c *Client) Answer(ctx context.Context, callbackID string) error {
	return c.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": callbackID}, nil)
}

// ClearButtons removes the buttons below a message.
func (c *Client) ClearButtons(ctx context.Context, chatID, messageID int64) error {
	return c.call(ctx, "editMessageReplyMarkup", map[string]any{"chat_id": chatID, "message_id": messageID}, nil)
}

// SetCommands fills the bot's "/" menu.
func (c *Client) SetCommands(ctx context.Context, commands []Command) error {
	return c.call(ctx, "setMyCommands", map[string]any{"commands": commands}, nil)
}

type Command struct {
	Name        string `json:"command"`
	Description string `json:"description"`
}

// Download fetches the content of a file sent to the bot.
func (c *Client) Download(ctx context.Context, fileID string) ([]byte, error) {
	var file struct {
		Path string `json:"file_path"`
	}
	if err := c.call(ctx, "getFile", map[string]any{"file_id": fileID}, &file); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/file/bot"+c.token+"/"+file.Path, nil)
	if err != nil {
		return nil, errors.New("telegram: bad file path")
	}

	res, err := c.http.Do(req)
	if err != nil {
		return nil, withoutURL(err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, &APIError{Code: res.StatusCode, Description: "file download failed"}
	}

	data, err := io.ReadAll(io.LimitReader(res.Body, maxPhotoBytes+1))
	if err != nil {
		return nil, withoutURL(err)
	}
	if len(data) > maxPhotoBytes {
		return nil, errors.New("telegram: file too large")
	}

	return data, nil
}

// call runs one API method and decodes its result into out.
func (c *Client) call(ctx context.Context, method string, params, out any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/bot"+c.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return errors.New("telegram: malformed bot token")
	}
	req.Header.Set("Content-Type", "application/json")

	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("telegram %s: %w", method, withoutURL(err))
	}
	defer res.Body.Close()

	var reply struct {
		OK          bool            `json:"ok"`
		Code        int             `json:"error_code"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxResponseBytes)).Decode(&reply); err != nil {
		return fmt.Errorf("telegram %s: HTTP %d: %w", method, res.StatusCode, err)
	}
	if !reply.OK {
		return &APIError{Code: reply.Code, Description: reply.Description}
	}
	if out == nil {
		return nil
	}

	return json.Unmarshal(reply.Result, out)
}

// withoutURL drops the URL from an HTTP error: it contains the bot token.
func withoutURL(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}

	return err
}
