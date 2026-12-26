package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/binary/proto"
	"google.golang.org/protobuf/proto"
)

// Real libwebp output: 20x10 pictures, and the start of a 512x300 animation.
const (
	webpLossy    = "UklGRkgAAABXRUJQVlA4IDwAAAAwAwCdASoUAAoAPm0skUWkIqGYBABABsSgC7LoB+AACEUAAP7wm0P/kFywuuRr/8gP+QH/ID/+PguzAAA="
	webpLossless = "UklGRhwAAABXRUJQVlA4TA8AAAAvE0ACAAcQ/Y/+ByKi/wEA"
	webpAlpha    = "UklGRmwAAABXRUJQVlA4WAoAAAAQAAAAEwAACQAAQUxQSAoAAAABB1CtiAhERP8DVlA4IDwAAAAwAwCdASoUAAoAPm0skUWkIqGYBABABsSgC7LoB+AACEUAAP7wm0P/kFywuuRr/8gP+QH/ID/+PguzAAA="
	webpAnimated = "UklGRpoEAABXRUJQVlA4WAoAAAACAAAA/wEAKwEAQU5JTQYAAAAAAAAAAABBTk1G"
)

func fromBase64(t *testing.T, s string) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// lottieZip builds a file laid out like WhatsApp's .was stickers.
func lottieZip(t *testing.T, name, animation string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	f, err := w.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(animation)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestParseWebP(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want stickerInfo
		ok   bool
	}{
		{"lossy", fromBase64(t, webpLossy), stickerInfo{20, 10, false, false}, true},
		{"lossless", fromBase64(t, webpLossless), stickerInfo{20, 10, false, false}, true},
		{"extended with alpha", fromBase64(t, webpAlpha), stickerInfo{20, 10, false, false}, true},
		{"animated", fromBase64(t, webpAnimated), stickerInfo{512, 300, true, false}, true},
		{"PNG", []byte("\x89PNG\r\n\x1a\n0000000000000000000000"), stickerInfo{}, false},
		{"empty", nil, stickerInfo{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := parseWebP(tc.data); got != tc.want || ok != tc.ok {
				t.Fatalf("got %+v, %v; want %+v, %v", got, ok, tc.want, tc.ok)
			}
			// Any truncation must be handled without a panic.
			for i := range tc.data {
				parseWebP(tc.data[:i])
			}
		})
	}
}

func TestPrepareOutboundMediaStickers(t *testing.T) {
	t.Chdir(t.TempDir())
	inChat := func(file string) string {
		path, err := filepath.Abs(filepath.Join("store", "1@lid", file))
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	static, animated := fromBase64(t, webpLossy), fromBase64(t, webpAnimated)
	lottie := lottieZip(t, "animation/animation.json", `{"v":"5.12.1","w":512,"h":500,"layers":[]}`)
	png := []byte("\x89PNG\r\n\x1a\n")
	downloaded := inChat("sticker_20261226_100000_ABC.webp")

	cases := []struct {
		name         string
		path         string
		data         []byte
		converted    []byte
		asSticker    bool
		caption      string
		wantErr      error
		wantCategory string
		wantMIME     string
		wantInfo     stickerInfo
	}{
		{name: "downloaded static sticker", path: downloaded, data: static,
			wantCategory: "sticker", wantMIME: "image/webp", wantInfo: stickerInfo{20, 10, false, false}},
		{name: "downloaded animated sticker", path: downloaded, data: animated,
			wantCategory: "sticker", wantMIME: "image/webp", wantInfo: stickerInfo{512, 300, true, false}},
		{name: "downloaded sticker with caption", path: downloaded, data: static, caption: "hi", wantErr: errStickerCaption},
		{name: "downloaded Lottie sticker", path: downloaded, data: lottie,
			wantCategory: "sticker", wantMIME: "application/was", wantInfo: stickerInfo{512, 500, true, true}},
		{name: "Lottie sticker with caption", path: downloaded, data: lottie, caption: "hi", wantErr: errStickerCaption},
		{name: "other ZIP named as a sticker", path: downloaded, data: lottieZip(t, "x.json", "{}"), wantErr: errStickerFormat},
		{name: "Lottie without a size", path: downloaded, data: lottieZip(t, "animation/animation.json", "{}"), wantErr: errStickerFormat},
		{name: "broken ZIP", path: downloaded, data: []byte("PK\x03\x04"), wantErr: errStickerFormat},
		{name: "ordinary WebP", path: "/outbox/photo.webp", data: static, wantErr: errWebPImage},
		{name: "sticker name outside store", path: "/outbox/sticker_20261226_100000_ABC.webp", data: static, wantErr: errWebPImage},
		{name: "received WebP picture saved as jpg", path: inChat("image_20261226_100000_ABC.jpg"), data: static, wantErr: errWebPImage},
		{name: "WebP converted to PNG", path: "/outbox/photo.webp", data: static, converted: png, caption: "hi",
			wantCategory: "image", wantMIME: "image/png"},
		{name: "created sticker", path: "/outbox/photo.png", data: png, converted: animated, asSticker: true,
			wantCategory: "sticker", wantMIME: "image/webp", wantInfo: stickerInfo{512, 300, true, false}},
		{name: "created sticker with caption", path: "/outbox/photo.png", data: png, converted: static, asSticker: true,
			caption: "hi", wantErr: errStickerCaption},
		{name: "as_sticker without WebP data", path: "/outbox/photo.png", data: png, asSticker: true, wantErr: errStickerFormat},
		{name: "ordinary JPEG", path: "/outbox/photo.jpg", data: []byte("\xff\xd8\xff"), caption: "hi",
			wantCategory: "image", wantMIME: "image/jpeg"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			media, data, err := prepareOutboundMedia(nil, tc.path, tc.data, tc.converted, tc.asSticker, tc.caption)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			if err != nil {
				return
			}
			want := outboundMedia{uploadType: whatsmeow.MediaImage, mimeType: tc.wantMIME, category: tc.wantCategory,
				filename: filepath.Base(tc.path), sticker: tc.wantInfo}
			if media != want {
				t.Errorf("got %+v, want %+v", media, want)
			}
			wantData := tc.data
			if tc.converted != nil {
				wantData = tc.converted
			}
			if !bytes.Equal(data, wantData) {
				t.Error("wrong bytes selected for upload")
			}
		})
	}

	t.Run("converted data that is not an image", func(t *testing.T) {
		if _, _, err := prepareOutboundMedia(nil, "/outbox/a.webp", static, []byte("SQLite format 3"), false, ""); err == nil {
			t.Fatal("accepted")
		}
	})
}

func TestNewStickerMessage(t *testing.T) {
	media := outboundMedia{uploadType: whatsmeow.MediaImage, mimeType: "image/webp", category: stickerCategory,
		sticker: stickerInfo{512, 300, true, false}}
	upload := whatsmeow.UploadResponse{URL: "https://mmg.whatsapp.net/x", DirectPath: "/x", MediaKey: []byte{1},
		FileEncSHA256: []byte{2}, FileSHA256: []byte{3}, FileLength: 4}
	want := &waProto.StickerMessage{
		Mimetype: proto.String("image/webp"), Width: proto.Uint32(512), Height: proto.Uint32(300), IsAnimated: proto.Bool(true),
		URL: proto.String("https://mmg.whatsapp.net/x"), DirectPath: proto.String("/x"), MediaKey: []byte{1},
		FileEncSHA256: []byte{2}, FileSHA256: []byte{3}, FileLength: proto.Uint64(4),
	}
	got := newStickerMessage(media, upload)
	if !proto.Equal(got, &waProto.Message{StickerMessage: want}) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// The upload key type must match the one recipients derive for stickers.
	if keyType := whatsmeow.GetMediaType(got.StickerMessage); keyType != media.uploadType {
		t.Fatalf("whatsmeow expects %q for stickers, uploaded as %q", keyType, media.uploadType)
	}

	media.mimeType, media.sticker.lottie = "application/was", true
	want.Mimetype, want.IsLottie = proto.String("application/was"), proto.Bool(true)
	wrapped := &waProto.Message{LottieStickerMessage: &waProto.FutureProofMessage{Message: &waProto.Message{StickerMessage: want}}}
	if got := newStickerMessage(media, upload); !proto.Equal(got, wrapped) {
		t.Fatalf("Lottie: got %v, want %v", got, wrapped)
	}
}

func TestApplyChatEphemeralSettingsSticker(t *testing.T) {
	for _, lottie := range []bool{false, true} {
		msg := newStickerMessage(outboundMedia{sticker: stickerInfo{lottie: lottie}}, whatsmeow.UploadResponse{})
		applyChatEphemeralSettings(msg, ChatEphemeralSettings{Expiration: 86400, SettingTimestamp: 1})
		if lottie {
			msg = msg.LottieStickerMessage.Message
		}
		if got := msg.StickerMessage.GetContextInfo().GetExpiration(); got != 86400 {
			t.Fatalf("lottie=%v: expiration = %d, want 86400", lottie, got)
		}
	}
}

// The test client is never connected, so a request that passes every check
// ends in 500 "Not connected" and nothing can be sent.
func TestSendEndpointStickers(t *testing.T) {
	t.Chdir(t.TempDir())
	chatDir := filepath.Join("store", "1@lid")
	if err := os.MkdirAll(chatDir, 0o700); err != nil {
		t.Fatal(err)
	}
	abs := func(dir, name, content string) string {
		path, err := filepath.Abs(writeFile(t, dir, name, content))
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	webp := string(fromBase64(t, webpLossy))
	sticker := abs(chatDir, "sticker_20261226_100000_ABC.webp", webp)
	picture := abs(chatDir, "image_20261226_100000_ABC.jpg", webp)

	cases := []struct {
		name       string
		body       map[string]any
		wantStatus int
		wantText   string
	}{
		{"downloaded sticker", map[string]any{"media_path": sticker}, 500, "Not connected"},
		{"sticker with caption", map[string]any{"media_path": sticker, "message": "hi"}, 400, "caption"},
		{"WebP picture", map[string]any{"media_path": picture}, 415, "converted"},
		{"media_data without path", map[string]any{"media_data": webpLossy, "as_sticker": true, "message": "hi"}, 400, "media_path"},
	}
	// Supplying converted bytes must not get around the path rules.
	for _, name := range []string{"whatsapp.db", "messages.db", ".bridge-token"} {
		path := abs("store", name, "secret")
		cases = append(cases, struct {
			name       string
			body       map[string]any
			wantStatus int
			wantText   string
		}{"blocked " + name, map[string]any{"media_path": path, "media_data": webpLossy, "as_sticker": true}, 403, "rejected"})
	}

	const token = "0123456789abcdef0123456789abcdef"
	handler := newRESTMux(newTestClient(&mockLIDStore{}), newTestMessageStore(t), 8080, token, nil)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.body["recipient"] = "1@s.whatsapp.net"
			body, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/send", bytes.NewReader(body))
			req.RemoteAddr = "127.0.0.1:54321"
			req.Header.Set("Authorization", "Bearer "+token)
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if resp.Code != tc.wantStatus || !strings.Contains(resp.Body.String(), tc.wantText) {
				t.Fatalf("got %d %q, want %d containing %q", resp.Code, resp.Body, tc.wantStatus, tc.wantText)
			}
		})
	}
}
