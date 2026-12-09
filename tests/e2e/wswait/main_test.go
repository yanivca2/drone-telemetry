package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fakeServer refuses the first connection, then waits for a subscription
// to logs and sends a telemetry event and a log event.
func fakeServer(t *testing.T) string {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		if _, data, err := conn.Read(r.Context()); err != nil || string(data) != `{"stream":"logs","sub":"wswait","type":"subscribe"}` {
			t.Errorf("first message = %s, %v; want a subscription to logs", data, err)
			return
		}
		for _, m := range []string{`not json`, `{"type":"event","stream":"telemetry","seq":1,"data":{}}`, `{"type":"event","stream":"logs","seq":2,"data":{"message":"hi"}}`} {
			if conn.Write(r.Context(), websocket.MessageText, []byte(m)) != nil {
				return
			}
		}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func TestWaitForEventRetriesThenReturnsTheFirstMatchingEvent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	msg, err := waitForEvent(ctx, fakeServer(t), "logs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(msg), `"message":"hi"`) {
		t.Fatalf("got %s", msg)
	}
}

func TestWaitForEventGivesUpAtTheDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, err := waitForEvent(ctx, "ws://127.0.0.1:1/ws", "logs"); err == nil {
		t.Fatal("no error when nothing is listening")
	}
}
