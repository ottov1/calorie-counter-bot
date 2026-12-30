package telegram

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

const secret = "123:s3cret"

func testClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()

	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(secret)
	c.baseURL = srv.URL

	return c
}

func TestUpdates(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bot"+secret+"/getUpdates" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":[{"update_id":7,"message":{"message_id":1,"date":60,
			"from":{"id":5},"chat":{"id":5,"type":"private"},"photo":[{"file_id":"a","width":1,"height":2}],"caption":"50g"}}]}`))
	})

	updates, err := c.Updates(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	m := updates[0].Message
	if updates[0].ID != 7 || m.Chat.Type != ChatPrivate || m.Photo[0].FileID != "a" || m.Caption != "50g" || m.SentAt().Unix() != 60 {
		t.Fatalf("update = %+v", updates[0])
	}
}

func TestAPIError(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized"}`))
	})

	_, err := c.Me(context.Background())
	var api *APIError
	if !errors.As(err, &api) || api.Code != http.StatusUnauthorized {
		t.Fatalf("err = %v", err)
	}
}

func TestErrorsHideToken(t *testing.T) {
	c := New(secret)
	c.baseURL = "http://127.0.0.1:1" // nothing listens here

	_, err := c.Me(context.Background())
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("err = %v", err)
	}
}

func TestSplit(t *testing.T) {
	tests := []struct {
		text string
		want []string
	}{
		{"short", []string{"short"}},
		{"12345\n789\nabc", []string{"12345\n789\n", "abc"}},
		{"🍕🍕🍕🍕\n🍕", []string{"🍕🍕🍕🍕\n", "🍕"}}, // an emoji counts as two
	}
	for _, tt := range tests {
		if got := split(tt.text, 10); !slices.Equal(got, tt.want) {
			t.Errorf("split(%q) = %q, want %q", tt.text, got, tt.want)
		}
	}
}
