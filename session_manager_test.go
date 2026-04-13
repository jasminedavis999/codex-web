package main

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/gorilla/websocket"
)

func TestScrollBufferKeepsTail(t *testing.T) {
	buffer := newScrollBuffer(5)

	buffer.Append([]byte("abc"))
	buffer.Append([]byte("def"))

	if got := string(buffer.Snapshot()); got != "bcdef" {
		t.Fatalf("expected tail to be kept, got %q", got)
	}
}

func TestRegisterClientQueuesSnapshotBeforeLiveOutput(t *testing.T) {
	session := &codexSession{
		buffer:  newScrollBuffer(1024),
		running: true,
		clients: make(map[*wsClient]struct{}),
	}
	session.buffer.Append([]byte("hello"))

	client := &wsClient{
		sendQueue: make(chan wsFrame, 8),
		done:      make(chan struct{}),
	}

	if !session.registerClient(client) {
		t.Fatal("expected client registration to succeed")
	}

	snapshotFrame := <-client.sendQueue
	if snapshotFrame.kind != websocket.TextMessage {
		t.Fatalf("expected text snapshot frame, got %d", snapshotFrame.kind)
	}

	var snapshot serverMessage
	if err := json.Unmarshal(snapshotFrame.data, &snapshot); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}

	if snapshot.Type != "snapshot" {
		t.Fatalf("expected snapshot message, got %q", snapshot.Type)
	}

	payload, err := base64.StdEncoding.DecodeString(snapshot.Data)
	if err != nil {
		t.Fatalf("decode snapshot payload: %v", err)
	}

	if string(payload) != "hello" {
		t.Fatalf("expected snapshot payload to match buffer, got %q", string(payload))
	}

	stateFrame := <-client.sendQueue
	if stateFrame.kind != websocket.TextMessage {
		t.Fatalf("expected text state frame, got %d", stateFrame.kind)
	}

	var state serverMessage
	if err := json.Unmarshal(stateFrame.data, &state); err != nil {
		t.Fatalf("unmarshal state: %v", err)
	}

	if state.Type != "state" {
		t.Fatalf("expected state message, got %q", state.Type)
	}

	if state.Running == nil || !*state.Running {
		t.Fatalf("expected running state, got %#v", state.Running)
	}

	session.appendOutput([]byte(" world"))

	liveFrame := <-client.sendQueue
	if liveFrame.kind != websocket.BinaryMessage {
		t.Fatalf("expected binary output frame, got %d", liveFrame.kind)
	}

	if string(liveFrame.data) != " world" {
		t.Fatalf("expected live frame payload, got %q", string(liveFrame.data))
	}
}
