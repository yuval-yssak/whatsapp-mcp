package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

type fakeContacts map[types.JID]types.ContactInfo

func (f fakeContacts) GetContact(_ context.Context, jid types.JID) (types.ContactInfo, error) {
	return f[jid], nil
}

type fakeLIDs map[types.JID]types.JID

func (f fakeLIDs) GetPNForLID(_ context.Context, lid types.JID) (types.JID, error) {
	return f[lid], nil
}

func TestParseGroupJID(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "120363000000000001@g.us", want: "120363000000000001@g.us"},
		{in: "  120363000000000001  ", want: "120363000000000001@g.us"},
		{in: "", wantErr: true},
		{in: "12025551234@s.whatsapp.net", wantErr: true},
		{in: "@g.us", wantErr: true},
	} {
		got, err := parseGroupJID(tc.in)
		if tc.wantErr {
			if !errors.Is(err, errNotGroupJID) {
				t.Errorf("parseGroupJID(%q) err = %v, want errNotGroupJID", tc.in, err)
			}
			continue
		}
		if err != nil || got.String() != tc.want {
			t.Errorf("parseGroupJID(%q) = %v, %v; want %s", tc.in, got, err, tc.want)
		}
	}
}

func TestBuildGroupParticipants(t *testing.T) {
	group := types.NewJID("120363000000000001", types.GroupServer)
	alicePN := types.NewJID("12025550001", types.DefaultUserServer)
	aliceLID := types.NewJID("111", types.HiddenUserServer)
	bobLID := types.NewJID("222", types.HiddenUserServer)
	bobPN := types.NewJID("12025550002", types.DefaultUserServer)
	carolLID := types.NewJID("333", types.HiddenUserServer)
	davePN := types.NewJID("12025550004", types.DefaultUserServer)

	info := &types.GroupInfo{
		JID:       group,
		GroupName: types.GroupName{Name: "Family"},
		Participants: []types.GroupParticipant{
			// Phone-addressed super admin whose LID is also known.
			{JID: alicePN, PhoneNumber: alicePN, LID: aliceLID, IsAdmin: true, IsSuperAdmin: true},
			// LID-addressed admin, phone number only via the LID store.
			{JID: bobLID, IsAdmin: true},
			// LID member nobody knows: only the server's display name.
			{JID: carolLID, DisplayName: "+1∙∙∙∙∙∙∙∙03"},
			// Phone-addressed member known only by push name.
			{JID: davePN},
		},
	}
	contacts := fakeContacts{
		alicePN: {Found: true, FullName: "Alice Address-Book", PushName: "alice"},
		davePN:  {Found: true, PushName: "Dave"},
	}
	lids := fakeLIDs{bobLID: bobPN}
	contacts[bobPN] = types.ContactInfo{Found: true, FullName: "Bob"}
	// A redacted-phone-only contact row has no name to offer.
	contacts[carolLID] = types.ContactInfo{Found: true, RedactedPhone: "+1∙∙∙∙∙∙∙∙03"}
	info.Participants[2].DisplayName = ""

	got := buildGroupParticipants(context.Background(), info, contacts, lids)

	if !got.Success || got.GroupJID != group.String() || got.Name != "Family" || got.ParticipantCount != 4 {
		t.Fatalf("header = %+v", got)
	}
	want := []GroupParticipant{
		{JID: alicePN.String(), PhoneNumber: "12025550001", LID: aliceLID.String(), Name: "Alice Address-Book", IsAdmin: true, IsSuperAdmin: true},
		{JID: bobLID.String(), PhoneNumber: "12025550002", LID: bobLID.String(), Name: "Bob", IsAdmin: true},
		{JID: carolLID.String(), LID: carolLID.String(), RedactedPhone: "+1∙∙∙∙∙∙∙∙03"},
		{JID: davePN.String(), PhoneNumber: "12025550004", Name: "Dave"},
	}
	for i, w := range want {
		if got.Participants[i] != w {
			t.Errorf("participant %d = %+v, want %+v", i, got.Participants[i], w)
		}
	}
}

func TestBuildGroupParticipantsEmptyGroupEncodesList(t *testing.T) {
	got := buildGroupParticipants(context.Background(), &types.GroupInfo{JID: types.NewJID("1", types.GroupServer)}, nil, nil)
	if got.Participants == nil || got.ParticipantCount != 0 {
		t.Fatalf("empty group = %+v, want an empty, non-nil list", got)
	}
}

func TestBuildGroupParticipantsFallsBackToServerDisplayName(t *testing.T) {
	lid := types.NewJID("444", types.HiddenUserServer)
	info := &types.GroupInfo{Participants: []types.GroupParticipant{{JID: lid, DisplayName: "+44∙∙∙∙∙∙∙∙55"}}}
	got := buildGroupParticipants(context.Background(), info, fakeContacts{}, fakeLIDs{})
	if p := got.Participants[0]; p.Name != "" || p.RedactedPhone != "+44∙∙∙∙∙∙∙∙55" {
		t.Fatalf("participant = %+v, want the display name as redacted_phone only", p)
	}
}

func TestGroupInfoErrorStatus(t *testing.T) {
	for err, want := range map[error]int{
		fmt.Errorf("wrap: %w", whatsmeow.ErrGroupNotFound): http.StatusNotFound,
		fmt.Errorf("wrap: %w", whatsmeow.ErrNotInGroup):    http.StatusForbidden,
		errors.New("timeout"):                              http.StatusBadGateway,
	} {
		if got := groupInfoErrorStatus(err); got != want {
			t.Errorf("groupInfoErrorStatus(%v) = %d, want %d", err, got, want)
		}
	}
}
