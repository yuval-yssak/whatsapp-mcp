package main

import (
	"encoding/binary"
	"errors"
	"net/http"
	"strings"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/binary/proto"
	"google.golang.org/protobuf/proto"
)

const stickerCategory = "sticker" // also the messages.media_type value

var (
	errStickerCaption = errors.New("stickers can't carry a caption; send the sticker without one and the text as a separate message")
	errStickerNotWebP = errors.New("sticker is not a WebP file (Lottie stickers can't be forwarded)")
	// iPhone doesn't display WebP inside an ImageMessage. The MCP server reacts
	// to this error's 415 status by converting the picture and sending it again.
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

	info, isWebP := parseWebP(data)
	if asSticker || media.category == stickerCategory {
		if caption != "" {
			return outboundMedia{}, nil, errStickerCaption
		}
		if !isWebP {
			return outboundMedia{}, nil, errStickerNotWebP
		}
		media.uploadType, media.mimeType, media.category = whatsmeow.MediaImage, "image/webp", stickerCategory
		media.webp = info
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
// is an ordinary picture.
func isDownloadedSticker(mediaPath string) bool {
	_, file, ok := downloadedMediaParts(mediaPath)
	return ok && strings.HasPrefix(file, "sticker_") && strings.HasSuffix(file, ".webp")
}

// newStickerMessage builds the message for an uploaded sticker. whatsmeow uses
// the image keys for stickers, so the upload must have been a MediaImage.
func newStickerMessage(media outboundMedia, upload whatsmeow.UploadResponse) *waProto.StickerMessage {
	return &waProto.StickerMessage{
		Mimetype:      proto.String(media.mimeType),
		Width:         proto.Uint32(media.webp.width),
		Height:        proto.Uint32(media.webp.height),
		IsAnimated:    proto.Bool(media.webp.animated),
		URL:           proto.String(upload.URL),
		DirectPath:    proto.String(upload.DirectPath),
		MediaKey:      upload.MediaKey,
		FileEncSHA256: upload.FileEncSHA256,
		FileSHA256:    upload.FileSHA256,
		FileLength:    proto.Uint64(upload.FileLength),
	}
}

type webpInfo struct {
	width, height uint32
	animated      bool
}

// parseWebP reads the canvas size and animation flag from a WebP header. ok is
// false when data is not WebP. Layout: RFC 9649.
func parseWebP(data []byte) (info webpInfo, ok bool) {
	if len(data) < 25 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return webpInfo{}, false
	}
	chunk, body := string(data[12:16]), data[20:]
	switch {
	case chunk == "VP8X" && len(body) >= 10: // extended: alpha, metadata or animation
		return webpInfo{
			width:    uint24(body[4:]) + 1,
			height:   uint24(body[7:]) + 1,
			animated: body[0]&0x02 != 0,
		}, true
	case chunk == "VP8L" && body[0] == 0x2f: // lossless
		bits := binary.LittleEndian.Uint32(body[1:])
		return webpInfo{width: bits&0x3fff + 1, height: bits>>14&0x3fff + 1}, true
	case chunk == "VP8 " && len(body) >= 10 && string(body[3:6]) == "\x9d\x01\x2a": // lossy
		return webpInfo{
			width:  uint32(binary.LittleEndian.Uint16(body[6:]) & 0x3fff),
			height: uint32(binary.LittleEndian.Uint16(body[8:]) & 0x3fff),
		}, true
	}
	return webpInfo{}, false
}

func uint24(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16
}
