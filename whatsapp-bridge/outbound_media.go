package main

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"go.mau.fi/whatsmeow"
)

// outboundMedia describes how a local file is presented to the recipient and
// recorded in messages.db.
type outboundMedia struct {
	uploadType whatsmeow.MediaType
	mimeType   string
	category   string      // messages.media_type value
	filename   string      // name shown to the recipient; never a full path
	sticker    stickerInfo // stickers only
}

// describeOutboundMedia classifies a file by extension, except where the name
// downloadMedia saved it under is known to be misleading:
//   - documents are saved without their original name or extension, so both are
//     restored from the message row;
//   - every audio message is saved as .ogg, whatever its real format;
//   - a downloaded sticker is a .webp like any other WebP picture.
func describeOutboundMedia(messageStore *MessageStore, mediaPath string, data []byte) outboundMedia {
	if name, ok := downloadedDocumentName(messageStore, mediaPath); ok {
		// Always a document, even for names like "clip.mp4": that is how the
		// original was sent.
		_, mimeType, _ := classifyMediaPath(name)
		if mimeType == "application/octet-stream" {
			// The sender gave no usable extension. Only unambiguous types are
			// listed: Office files are detected as plain ZIP, M4A audio as MP4 video.
			detected := http.DetectContentType(data)
			if ext := detectableDocumentExtensions[detected]; ext != "" {
				mimeType, name = detected, name+ext
			}
		}
		return outboundMedia{uploadType: whatsmeow.MediaDocument, mimeType: mimeType, category: "document", filename: name}
	}

	uploadType, mimeType, category := classifyMediaPath(mediaPath)
	if uploadType == whatsmeow.MediaAudio {
		if sniffed := sniffNonOggAudio(data); sniffed != "" {
			mimeType = sniffed
		}
	}
	if isDownloadedSticker(mediaPath) {
		category = stickerCategory
	}
	return outboundMedia{uploadType: uploadType, mimeType: mimeType, category: category, filename: outboundFileName(mediaPath)}
}

var detectableDocumentExtensions = map[string]string{
	"application/pdf": ".pdf",
	"image/jpeg":      ".jpg",
	"image/png":       ".png",
}

// downloadedDocumentName reports whether mediaPath is a document downloadMedia
// saved as store/<chat>/document_<YYYYMMDD_HHMMSS>_<message ID>, and returns
// its original filename, or the on-disk one if the original is unknown.
func downloadedDocumentName(messageStore *MessageStore, mediaPath string) (string, bool) {
	chatComponent, file, ok := downloadedMediaParts(mediaPath)
	if !ok || messageStore == nil {
		return "", false
	}
	const timestampLen = len("20060102_150405")
	rest, ok := strings.CutPrefix(file, "document_")
	if !ok || len(rest) <= timestampLen+1 || rest[timestampLen] != '_' {
		return "", false
	}

	var filename sql.NullString
	// mediaDownloadStorePaths replaces ":" with "_" in the directory name.
	err := messageStore.db.QueryRow(
		"SELECT filename FROM messages WHERE id = ? AND REPLACE(chat_jid, ':', '_') = ? AND media_type = 'document'",
		rest[timestampLen+1:], chatComponent,
	).Scan(&filename)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			fmt.Printf("Warning: failed to look up original document name: %v\n", err)
		}
	}
	if filename.String == "" {
		return file, true
	}
	// The original sender chose this name, so reduce it to a bare filename.
	return outboundFileName(filename.String), true
}

// sniffNonOggAudio returns the MIME type of the non-Ogg audio formats WhatsApp
// accepts, or "" when data is Ogg or unrecognized.
func sniffNonOggAudio(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte("ID3")):
		return "audio/mpeg"
	case bytes.HasPrefix(data, []byte("#!AMR")):
		return "audio/amr"
	case len(data) >= 8 && string(data[4:8]) == "ftyp":
		return "audio/mp4"
	case len(data) >= 2 && data[0] == 0xFF && data[1]&0xF6 == 0xF0:
		return "audio/aac" // ADTS: 12-bit sync, layer bits 00
	case len(data) >= 2 && data[0] == 0xFF && data[1]&0xE0 == 0xE0 && data[1]&0x06 != 0:
		return "audio/mpeg" // bare MPEG frame: 11-bit sync, layer bits set
	}
	return ""
}
