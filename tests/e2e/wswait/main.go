// Command wswait connects to the server's /ws and waits for the first event on
// a stream, printing it. It retries the connection until the server is up.
// End-to-end drills use it to check that data flows through the stack.
//
//	go run ./tests/e2e/wswait -url ws://localhost:8080/ws -stream logs -timeout 30s
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/coder/websocket"
)

func main() {
	url := flag.String("url", "ws://localhost:8080/ws", "WebSocket URL")
	stream := flag.String("stream", "logs", "stream to wait for")
	timeout := flag.Duration("timeout", 30*time.Second, "how long to wait in total")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	msg, err := waitForEvent(ctx, *url, *stream)
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "wswait: no %q event from %s within %v: %v\n", *stream, *url, *timeout, err)
		os.Exit(1)
	}
	fmt.Println(string(msg))
}

// waitForEvent returns the first event on stream, connecting (and reconnecting)
// until ctx is done.
func waitForEvent(ctx context.Context, url, stream string) ([]byte, error) {
	var lastErr error
	for {
		msg, err := readUntil(ctx, url, stream)
		if err == nil {
			return msg, nil
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return nil, errors.Join(ctx.Err(), lastErr)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func readUntil(ctx context.Context, url, stream string) ([]byte, error) {
	conn, resp, err := websocket.Dial(ctx, url, nil)
	if resp != nil && resp.Body != nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(1 << 20)
	// The server sends only what a client subscribes to.
	sub, _ := json.Marshal(map[string]string{"type": "subscribe", "sub": "wswait", "stream": stream}) //nolint:errchkjson // strings only
	if err := conn.Write(ctx, websocket.MessageText, sub); err != nil {
		return nil, err
	}
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return nil, err
		}
		var m struct{ Type, Stream string }
		if json.Unmarshal(data, &m) == nil && m.Type == "event" && m.Stream == stream {
			return data, nil
		}
	}
}
