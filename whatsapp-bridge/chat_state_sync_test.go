package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

func newMigratedTestStore(t *testing.T) *MessageStore {
	t.Helper()
	store := newTestMessageStore(t)
	if err := ensureMessageStoreSchema(store.db); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestSyncChatState(t *testing.T) {
	brokenSnapshot := fmt.Errorf("failed to verify snapshot: %w", appstate.ErrMismatchingLTHash)
	tests := []struct {
		name           string
		version        uint64
		backfilled     bool
		force          bool
		syncErr        error
		wantOK         bool
		wantFullSyncs  int
		wantRecoveries int
	}{
		// The regression: a restart must not wipe a working collection.
		{name: "stored state survives a broken server snapshot", version: 204, backfilled: true, syncErr: brokenSnapshot, wantOK: true},
		{name: "never backfilled", version: 204, wantOK: true, wantFullSyncs: 2},
		{name: "re-paired device has no version", backfilled: true, wantOK: true, wantFullSyncs: 2},
		{name: "forced", version: 204, backfilled: true, force: true, wantOK: true, wantFullSyncs: 2},
		{name: "broken server snapshot asks the phone", syncErr: brokenSnapshot, wantFullSyncs: 2, wantRecoveries: 2},
		{name: "other failures don't bother the phone", syncErr: errors.New("offline"), wantFullSyncs: 2},
	}
	tempFailureLog(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newMigratedTestStore(t)
			if tt.backfilled {
				for _, name := range chatStatePatches {
					if err := store.MarkAppStateBackfilled(name); err != nil {
						t.Fatal(err)
					}
				}
			}
			f := &fakeAppStateClient{version: tt.version, syncErr: tt.syncErr}
			ok := syncChatState(context.Background(), f, store, tt.force, waLog.Noop)
			if ok != tt.wantOK || len(f.fullSyncs) != tt.wantFullSyncs || f.recoveries != tt.wantRecoveries {
				t.Fatalf("ok=%v fullSyncs=%v recoveries=%d", ok, f.fullSyncs, f.recoveries)
			}
		})
	}
}

func TestAppStateSyncCompleteMarksBackfilled(t *testing.T) {
	t.Cleanup(func() { chatStateFullSynced.Store(false) })
	for _, recovery := range []bool{false, true} {
		chatStateFullSynced.Store(false)
		store := newMigratedTestStore(t)
		handleChatStateEvent(nil, store, &events.AppStateSyncComplete{
			Name: appstate.WAPatchRegularHigh, Version: 202, Recovery: recovery,
		}, waLog.Noop)
		if done, err := store.AppStateBackfilled(appstate.WAPatchRegularHigh); err != nil || !done {
			t.Fatalf("recovery=%v: backfilled=%v err=%v", recovery, done, err)
		}
		if done, _ := store.AppStateBackfilled(appstate.WAPatchRegularLow); done {
			t.Fatal("regular_low marked too")
		}
		if chatStateFullSynced.Load() == recovery {
			t.Fatalf("recovery=%v: chatStateFullSynced=%v", recovery, !recovery)
		}
	}
}

func TestAppStateBackfillsSeededOnUpgrade(t *testing.T) {
	for _, hasRows := range []bool{false, true} {
		store := newMigratedTestStore(t)
		// Back to a database from before the table existed.
		stmts := []string{`DROP TABLE app_state_backfills`}
		if hasRows {
			stmts = append(stmts,
				`INSERT INTO starred_messages (chat_jid, message_id, starred, starred_ts) VALUES ('a', 'm', 1, 5)`,
				`INSERT INTO chats (jid, archived, archived_ts) VALUES ('a', 0, 5)`)
		}
		for _, stmt := range stmts {
			if _, err := store.db.Exec(stmt); err != nil {
				t.Fatal(err)
			}
		}
		if err := ensureMessageStoreSchema(store.db); err != nil {
			t.Fatal(err)
		}
		for _, name := range chatStatePatches {
			if done, err := store.AppStateBackfilled(name); err != nil || done != hasRows {
				t.Fatalf("%s: backfilled=%v err=%v, want %v", name, done, err, hasRows)
			}
		}
	}
}
