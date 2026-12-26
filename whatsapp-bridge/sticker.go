package main

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/binary/proto"
	"google.golang.org/protobuf/proto"
)

const stickerCategory = "sticker" // also the messages.media_type value

var (
	errStickerCaption = errors.New("stickers can't carry a caption; send the sticker without one and the text as a separate message")
	errStickerFormat  = errors.New("sticker is neither a WebP file nor a WhatsApp Lottie animation")
	// Pictures go out only as JPEG or PNG, the formats WhatsApp apps themselves
	// send. The MCP server reacts to this error's 415 status by converting the
	// picture and sending it again.
	errWebPImage = errors.New("WebP pictures must be converted to JPEG or PNG before sending")
)

// prepareOutboundMedia decides how a file is sent and returns the bytes to
// upload. converted, when not nil, replaces the file's own bytes: the MCP
// server uses it for pictures it converted. The caller must still have
// validated mediaPath, the file those bytes were made from.
func prepareOutboundMedia(messageStore *MessageStore, mediaPath string, data, converted []byte, asSticker bool, caption string) (outboundMedia, []byte, error) {
	media := describeOutboundMedia(messageStore, mediaPath, data)
	if converted != nil {
		data = converted
		media = outboundMedia{uploadType: whatsmeow.MediaImage, category: "image", filename: outboundFileName(mediaPath)}
		if !asSticker {
			media.mimeType = http.DetectContentType(data)
			if media.mimeType != "image/jpeg" && media.mimeType != "image/png" {
				return outboundMedia{}, nil, errors.New("media_data must be JPEG or PNG, or WebP for a sticker")
			}
		}
	}

	webp, isWebP := parseWebP(data)
	if asSticker || media.category == stickerCategory {
		if caption != "" {
			return outboundMedia{}, nil, errStickerCaption
		}
		media.uploadType, media.mimeType, media.category = whatsmeow.MediaImage, "image/webp", stickerCategory
		media.sticker = webp
		if !isWebP {
			lottie, ok := parseLottie(data)
			if !ok {
				return outboundMedia{}, nil, errStickerFormat
			}
			media.mimeType, media.sticker = "application/was", lottie
		}
		return media, data, nil
	}
	// Checked by content as well: received pictures are always saved as .jpg.
	if media.category == "image" && (isWebP || media.mimeType == "image/webp") {
		return outboundMedia{}, nil, errWebPImage
	}
	return media, data, nil
}

// isDownloadedSticker reports whether mediaPath is a sticker downloadMedia
// saved as store/<chat>/sticker_<timestamp>_<message ID>.webp. Any other .webp
// is an ordinary picture. Lottie stickers get the .webp name too.
func isDownloadedSticker(mediaPath string) bool {
	_, file, ok := downloadedMediaParts(mediaPath)
	return ok && strings.HasPrefix(file, "sticker_") && strings.HasSuffix(file, ".webp")
}

// newStickerMessage builds the message for an uploaded sticker. whatsmeow uses
// the image keys for stickers, so the upload must have been a MediaImage.
func newStickerMessage(media outboundMedia, upload whatsmeow.UploadResponse) *waProto.Message {
	msg := &waProto.Message{StickerMessage: &waProto.StickerMessage{
		Mimetype:      proto.String(media.mimeType),
		Width:         proto.Uint32(media.sticker.width),
		Height:        proto.Uint32(media.sticker.height),
		IsAnimated:    proto.Bool(media.sticker.animated),
		URL:           proto.String(upload.URL),
		DirectPath:    proto.String(upload.DirectPath),
		MediaKey:      upload.MediaKey,
		FileEncSHA256: upload.FileEncSHA256,
		FileSHA256:    upload.FileSHA256,
		FileLength:    proto.Uint64(upload.FileLength),
	}}
	if media.sticker.lottie {
		// Phones only render Lottie stickers inside this wrapper.
		msg.StickerMessage.IsLottie = proto.Bool(true)
		msg = &waProto.Message{LottieStickerMessage: &waProto.FutureProofMessage{Message: msg}}
	}
	return msg
}

type stickerInfo struct {
	width, height uint32
	animated      bool
	lottie        bool
}

// parseLottie reads the canvas size of a WhatsApp Lottie sticker (.was): a ZIP
// holding the vector animation and a token that signs it, so the file must be
// forwarded unchanged.
func parseLottie(data []byte) (info stickerInfo, ok bool) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return stickerInfo{}, false
	}
	file, err := archive.Open("animation/animation.json")
	if err != nil {
		return stickerInfo{}, false
	}
	defer func() { _ = file.Close() }()
	var animation struct {
		Width  uint32 `json:"w"`
		Height uint32 `json:"h"`
	}
	const maxAnimationSize = 10 << 20 // real ones are a few hundred KB
	if err := json.NewDecoder(io.LimitReader(file, maxAnimationSize)).Decode(&animation); err != nil ||
		animation.Width == 0 || animation.Height == 0 {
		return stickerInfo{}, false
	}
	return stickerInfo{width: animation.Width, height: animation.Height, animated: true, lottie: true}, true
}

// parseWebP reads the canvas size and animation flag from a WebP header. ok is
// false when data is not WebP. Layout: RFC 9649.
func parseWebP(data []byte) (info stickerInfo, ok bool) {
	if len(data) < 25 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return stickerInfo{}, false
	}
	chunk, body := string(data[12:16]), data[20:]
	switch {
	case chunk == "VP8X" && len(body) >= 10: // extended: alpha, metadata or animation
		return stickerInfo{
			width:    uint24(body[4:]) + 1,
			height:   uint24(body[7:]) + 1,
			animated: body[0]&0x02 != 0,
		}, true
	case chunk == "VP8L" && body[0] == 0x2f: // lossless
		bits := binary.LittleEndian.Uint32(body[1:])
		return stickerInfo{width: bits&0x3fff + 1, height: bits>>14&0x3fff + 1}, true
	case chunk == "VP8 " && len(body) >= 10 && string(body[3:6]) == "\x9d\x01\x2a": // lossy
		return stickerInfo{
			width:  uint32(binary.LittleEndian.Uint16(body[6:]) & 0x3fff),
			height: uint32(binary.LittleEndian.Uint16(body[8:]) & 0x3fff),
		}, true
	}
	return stickerInfo{}, false
}

func uint24(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16
}
