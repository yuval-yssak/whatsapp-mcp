package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
)

func TestDescribeOutboundMediaRestoresDownloadedDocumentName(t *testing.T) {
	t.Chdir(t.TempDir())
	ts := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name, chat, id, stored string
		data                   string
		wantName, wantMIME     string
	}{
		{"pdf", "123-456@g.us", "ABC", "invoice.pdf", "x", "invoice.pdf", "application/pdf"},
		{"media sent as document", "1@s.whatsapp.net", "A_B", "clip.mp4", "x", "clip.mp4", "video/mp4"},
		{"device JID", "1:2@s.whatsapp.net", "DEV", "photo.png", "x", "photo.png", "image/png"},
		{"path in sender-chosen name", "1@lid", "EVIL", "../../x/invoice.pdf", "x", "invoice.pdf", "application/pdf"},
		{"no extension", "1@lid", "NOEXT", "README", "x", "README", "application/octet-stream"},
		{"no extension, PDF content", "1@lid", "PDF", "Invoice no. 5", "%PDF-1.7\n", "Invoice no. 5.pdf", "application/pdf"},
		{"no extension, ZIP or Office content", "1@lid", "ZIP", "Report", "PK\x03\x04", "Report", "application/octet-stream"},
		{"no extension, M4A content", "1@lid", "M4A", "recording", "\x00\x00\x00\x18ftypM4A \x00\x00\x00\x00isommp42", "recording", "application/octet-stream"},
		{"no stored name", "1@lid", "NONAME", "", "%PDF-1.7\n", "document_20261223_100000_NONAME.pdf", "application/pdf"},
	}
	ms := newTestMessageStore(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ms.StoreChat(tc.chat, "", ts); err != nil {
				t.Fatal(err)
			}
			if err := ms.StoreMessage(tc.id, tc.chat, "1", "", ts, false, "document", tc.stored,
				"https://mmg.whatsapp.net/x", []byte{1}, []byte{2}, []byte{3}, 1, ""); err != nil {
				t.Fatal(err)
			}
			_, path, _, err := mediaDownloadStorePaths(tc.chat, "document", tc.id, ts)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.data), 0o600); err != nil {
				t.Fatal(err)
			}
			resolved, err := validateMediaPath(path, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := describeOutboundMedia(ms, resolved, []byte(tc.data))
			want := outboundMedia{uploadType: whatsmeow.MediaDocument, mimeType: tc.wantMIME, category: "document", filename: tc.wantName}
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}

	t.Run("unknown message keeps the on-disk name", func(t *testing.T) {
		_, path, name, err := mediaDownloadStorePaths("1@lid", "document", "MISSING", ts)
		if err != nil {
			t.Fatal(err)
		}
		if got := describeOutboundMedia(ms, path, nil); got.filename != name || got.category != "document" {
			t.Fatalf("got %+v, want document named %q", got, name)
		}
	})
}

func TestDescribeOutboundMediaAudioFormat(t *testing.T) {
	const ogg = "audio/ogg; codecs=opus"
	cases := []struct{ name, data, want string }{
		{"ogg", "OggS\x00\x02", ogg},
		{"mp3 with tag", "ID3\x04", "audio/mpeg"},
		{"bare mp3", "\xff\xfb\x90\x00", "audio/mpeg"},
		{"m4a", "\x00\x00\x00\x20ftypM4A ", "audio/mp4"},
		{"adts aac", "\xff\xf1\x50\x80", "audio/aac"},
		{"amr", "#!AMR\n", "audio/amr"},
		{"unrecognized", "garbage", ogg}, // analyzeOggOpus then rejects it
		{"empty", "", ogg},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := describeOutboundMedia(nil, "/outbox/a.ogg", []byte(tc.data))
			if got.uploadType != whatsmeow.MediaAudio || got.category != "audio" || got.mimeType != tc.want {
				t.Fatalf("got %+v, want audio with MIME %q", got, tc.want)
			}
		})
	}
}
