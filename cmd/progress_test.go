package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestNewDownloadProgressJSON(t *testing.T) {
	var buf bytes.Buffer
	pb, stop := newDownloadProgress(false, true, true, &buf)
	if pb == nil {
		t.Fatal("expected progress bar when jsonProgress is true")
	}

	pb.ChangeMax64(1000)
	if err := pb.Add64(250); err != nil {
		t.Fatalf("Add64(250) failed: %v", err)
	}
	if err := pb.Add64(750); err != nil {
		t.Fatalf("Add64(750) failed: %v", err)
	}
	stop()
	// Calling stop twice must be idempotent.
	stop()

	raw := strings.TrimSpace(buf.String())
	if raw == "" {
		t.Fatal("expected at least one JSON progress line on stderr")
	}

	lines := strings.Split(raw, "\n")
	var last downloadProgressEvent
	for _, line := range lines {
		var ev downloadProgressEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("invalid progress JSON %q: %v", line, err)
		}
		if ev.Type != "progress" {
			t.Fatalf("unexpected event type %q", ev.Type)
		}
		last = ev
	}

	if last.DownloadedBytes != 1000 || last.TotalBytes != 1000 || last.Percent != 100 {
		t.Fatalf("unexpected final progress event: %+v", last)
	}
}

func TestJSONProgressFlagRegistered(t *testing.T) {
	dl := downloadCmd()
	if dl.Flags().Lookup("json-progress") == nil {
		t.Fatal("download command missing --json-progress flag")
	}

	tf, _, err := testflightCmd().Find([]string{"download"})
	if err != nil {
		t.Fatalf("failed to find testflight download command: %v", err)
	}
	if tf.Flags().Lookup("json-progress") == nil {
		t.Fatal("testflight download command missing --json-progress flag")
	}
}
