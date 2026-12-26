package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"
)

// App-state failures (stars, chat-state syncs) come and go days apart, and
// the bridge's stdout is often kept only briefly because it carries message
// text. Failures also go to a small file that holds none, so a report can be
// diagnosed later.

var (
	appStateFailureLogPath     = "store/app-state-failures.log"
	appStateFailureLogMaxBytes = int64(1 << 20)
	appStateFailureLogMu       sync.Mutex
)

type appStateFailure struct {
	Time       string `json:"time"`
	Op         string `json:"op"` // star, unstar or sync
	MessageID  string `json:"message_id,omitempty"`
	Collection string `json:"collection,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error"`
}

// logAppStateFailure appends one JSON line. When the file is full it becomes
// ".1", replacing the previous one. Failing to log never fails the caller.
func logAppStateFailure(f appStateFailure, started time.Time, err error) {
	f.Time = time.Now().UTC().Format(time.RFC3339)
	f.DurationMS = time.Since(started).Milliseconds()
	f.Error = err.Error()
	if writeErr := appendAppStateFailure(f); writeErr != nil {
		fmt.Printf("Warning: failed to write %s: %v\n", appStateFailureLogPath, writeErr)
	}
}

func appendAppStateFailure(f appStateFailure) error {
	line, err := json.Marshal(f)
	if err != nil {
		return err
	}
	appStateFailureLogMu.Lock()
	defer appStateFailureLogMu.Unlock()
	if info, err := os.Stat(appStateFailureLogPath); err == nil && info.Size() >= appStateFailureLogMaxBytes {
		if err := os.Rename(appStateFailureLogPath, appStateFailureLogPath+".1"); err != nil {
			return err
		}
	}
	file, err := os.OpenFile(appStateFailureLogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(line, '\n'))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}
