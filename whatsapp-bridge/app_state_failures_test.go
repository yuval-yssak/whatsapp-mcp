package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	waLog "go.mau.fi/whatsmeow/util/log"
)

func tempFailureLog(t *testing.T) string {
	t.Helper()
	path, maxBytes := appStateFailureLogPath, appStateFailureLogMaxBytes
	t.Cleanup(func() { appStateFailureLogPath, appStateFailureLogMaxBytes = path, maxBytes })
	appStateFailureLogPath = filepath.Join(t.TempDir(), "failures.log")
	return appStateFailureLogPath
}

func readFailures(t *testing.T, path string) []appStateFailure {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []appStateFailure
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var f appStateFailure
		if err := json.Unmarshal([]byte(line), &f); err != nil {
			t.Fatalf("bad line %q: %v", line, err)
		}
		out = append(out, f)
	}
	return out
}

func TestLogAppStateFailure(t *testing.T) {
	path := tempFailureLog(t)
	started := time.Now().Add(-2 * time.Second)
	logAppStateFailure(appStateFailure{Op: "star", MessageID: "m1"}, started, errors.New("first\nline two"))
	logAppStateFailure(appStateFailure{Op: "unstar", MessageID: "m2"}, started, errors.New("second"))
	got := readFailures(t, path)
	if len(got) != 2 || got[0].MessageID != "m1" || got[0].Error != "first\nline two" || got[0].DurationMS < 2000 || got[1].Op != "unstar" {
		t.Fatalf("got %+v", got)
	}
	assertPermissionBits(t, path, 0o600)

	appStateFailureLogMaxBytes = 1
	logAppStateFailure(appStateFailure{Op: "star", MessageID: "m3"}, started, errors.New("third"))
	if got := readFailures(t, path); len(got) != 1 || got[0].MessageID != "m3" {
		t.Fatalf("after rotation: %+v", got)
	}
	if got := readFailures(t, path+".1"); len(got) != 2 {
		t.Fatalf("rotated file: %+v", got)
	}
}

func TestSyncChatStateLogsFailures(t *testing.T) {
	path := tempFailureLog(t)
	f := &fakeAppStateClient{syncErr: errors.New("offline")}
	syncChatState(context.Background(), f, newMigratedTestStore(t), false, waLog.Noop)
	got := readFailures(t, path)
	if len(got) != 2 || got[1].Op != "sync" || got[1].Collection != string(appstate.WAPatchRegularHigh) || got[1].Error != "offline" {
		t.Fatalf("got %+v", got)
	}
}
