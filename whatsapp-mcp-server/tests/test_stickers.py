import base64
import io
import random

import pytest
from PIL import Image

import stickers
import whatsapp

RECIPIENT = "12025551234@s.whatsapp.net"


def _noise(size, seed=0):
    return Image.frombytes("RGB", size, random.Random(seed).randbytes(size[0] * size[1] * 3))


def _open(data):
    return Image.open(io.BytesIO(data))


def _save_animation(path, frames, duration, **kwargs):
    frames[0].save(path, save_all=True, append_images=frames[1:], duration=duration, loop=0, **kwargs)
    return str(path)


def _total_duration(im):
    total = 0
    for index in range(im.n_frames):
        im.seek(index)
        im.load()
        total += im.info["duration"]
    return total


@pytest.mark.parametrize("name", ["a.png", "a.jpg", "a.webp"])
def test_static_sticker_is_padded_to_512_with_transparency(tmp_path, name):
    path = tmp_path / name
    Image.new("RGB", (300, 150), "red").save(path)

    data = stickers.make_sticker(str(path))

    im = _open(data)
    assert (im.format, im.size, getattr(im, "n_frames", 1)) == ("WEBP", (512, 512), 1)
    rgba = im.convert("RGBA")
    assert rgba.getpixel((256, 20))[3] == 0  # padding above
    assert rgba.getpixel((256, 490))[3] == 0  # padding below
    red, green, _, alpha = rgba.getpixel((5, 256))  # scaled up to the full width
    assert red > 200 and green < 50 and alpha == 255


def test_static_sticker_compresses_to_limit(tmp_path):
    path = tmp_path / "noise.png"
    _noise((900, 900)).save(path)

    data = stickers.make_sticker(str(path))

    assert len(data) <= stickers.MAX_STATIC_BYTES
    assert _open(data).size == (512, 512)


def test_exif_rotation_is_applied(tmp_path):
    path = tmp_path / "rotated.jpg"
    exif = Image.Exif()
    exif[0x0112] = 6  # shown rotated by 90 degrees, so 200x100 becomes portrait
    Image.new("RGB", (200, 100), "blue").save(path, exif=exif)

    im = _open(stickers.make_sticker(str(path))).convert("RGBA")

    assert im.getpixel((256, 5))[3] == 255
    assert im.getpixel((5, 256))[3] == 0


@pytest.mark.parametrize("name", ["a.webp", "a.png"])
def test_animated_sticker_keeps_animation(tmp_path, name):
    frames = [Image.new("RGBA", (200, 100), color) for color in ("red", "green", "blue")]
    path = _save_animation(tmp_path / name, frames, 200)

    im = _open(stickers.make_sticker(path))

    assert (im.format, im.size, im.n_frames) == ("WEBP", (512, 512), 3)
    assert _total_duration(im) == 600


def test_animated_sticker_compresses_to_limit_and_keeps_duration(tmp_path):
    frames = [_noise((256, 256), seed) for seed in range(10)]
    path = _save_animation(tmp_path / "noise.webp", frames, 50, quality=80)

    data = stickers.make_sticker(path)

    assert len(data) <= stickers.MAX_ANIMATED_BYTES
    im = _open(data)
    assert im.n_frames > 1
    assert _total_duration(im) == 500


def test_merging_short_frames_lowers_frame_rate_but_not_duration():
    frames = [("a", 20), ("b", 20), ("c", 20), ("d", 100), ("e", 30)]

    assert stickers._merge_short_frames(frames, 40) == [("a", 40), ("c", 120), ("e", 30)]


def test_animation_over_ten_seconds_is_rejected(tmp_path):
    frames = [Image.new("RGB", (64, 64), color) for color in ("red", "green", "blue")]
    path = _save_animation(tmp_path / "long.webp", frames, 4000)

    with pytest.raises(stickers.ConversionError, match="10 second"):
        stickers.make_sticker(path)


@pytest.mark.parametrize("frame_count", [1, 2])
def test_valid_sticker_is_not_recompressed(tmp_path, frame_count):
    path = tmp_path / "ready.webp"
    frames = [Image.new("RGBA", (512, 512), color) for color in ("red", "blue")][:frame_count]
    _save_animation(path, frames, 100)

    assert stickers.make_sticker(str(path)) == path.read_bytes()


def test_unsupported_or_broken_files_are_rejected(tmp_path):
    gif = tmp_path / "a.png"  # content decides, not the extension
    Image.new("P", (10, 10)).save(gif, "GIF")
    whole = io.BytesIO()
    _noise((100, 100)).save(whole, "PNG")
    truncated = tmp_path / "truncated.png"
    truncated.write_bytes(whole.getvalue()[:2000])

    for path in (gif, truncated):
        with pytest.raises(stickers.ConversionError):
            stickers.make_sticker(str(path))


@pytest.mark.parametrize(
    ("mode", "color", "expected"),
    [("RGB", (200, 30, 30), "JPEG"), ("RGBA", (200, 30, 30, 255), "JPEG"), ("RGBA", (200, 30, 30, 90), "PNG")],
)
def test_webp_picture_format_depends_on_transparency(tmp_path, mode, color, expected):
    path = tmp_path / "a.webp"
    Image.new(mode, (40, 30), color).save(path, lossless=True)

    im = _open(stickers.webp_to_picture(str(path)))

    assert (im.format, im.size) == (expected, (40, 30))
    assert abs(im.getpixel((5, 5))[0] - 200) < 5


def test_animated_webp_picture_is_rejected(tmp_path):
    frames = [Image.new("RGB", (64, 64), color) for color in ("red", "blue")]
    path = _save_animation(tmp_path / "a.webp", frames, 100)

    with pytest.raises(stickers.ConversionError, match="send_sticker"):
        stickers.webp_to_picture(path)


class _Bridge:
    """Records /send payloads and answers with the given status codes in turn."""

    def __init__(self, monkeypatch, *statuses):
        self.payloads = []
        self._statuses = list(statuses)
        monkeypatch.setattr(whatsapp.requests, "post", self._post)

    def _post(self, url, json, headers=None):
        assert url.endswith("/send")
        self.payloads.append(dict(json))
        return _Response(self._statuses.pop(0))


class _Response:
    def __init__(self, status_code):
        self.status_code = status_code
        self.text = "bridge says no"

    def json(self):
        return {"success": True, "message": "sent"}


def test_send_sticker_sends_source_path_and_converted_data(monkeypatch, tmp_path):
    path = tmp_path / "a.png"
    Image.new("RGB", (100, 100), "red").save(path)
    bridge = _Bridge(monkeypatch, 200)

    assert whatsapp.send_sticker(RECIPIENT, str(path)) == (True, "sent")

    (payload,) = bridge.payloads
    assert payload["media_path"] == str(path)  # so the bridge can apply its path rules
    assert payload["as_sticker"] is True
    assert "message" not in payload
    assert _open(base64.b64decode(payload["media_data"])).size == (512, 512)


def test_send_sticker_rejects_non_image_without_calling_bridge(monkeypatch, tmp_path):
    path = tmp_path / "whatsapp.db"
    path.write_bytes(b"SQLite format 3\x00")
    bridge = _Bridge(monkeypatch)

    success, message = whatsapp.send_sticker(RECIPIENT, str(path))

    assert success is False
    assert "Not a readable" in message
    assert bridge.payloads == []


def test_send_file_converts_webp_only_when_bridge_asks(monkeypatch, tmp_path):
    path = tmp_path / "a.webp"
    Image.new("RGB", (100, 100), "red").save(path)
    bridge = _Bridge(monkeypatch, 415, 200)

    assert whatsapp.send_file(RECIPIENT, str(path), "hello") == (True, "sent")

    first, second = bridge.payloads
    assert "media_data" not in first
    assert second["message"] == "hello"
    assert second["media_path"] == str(path)
    assert _open(base64.b64decode(second["media_data"])).format == "JPEG"


def test_send_file_leaves_downloaded_sticker_alone(monkeypatch, tmp_path):
    path = tmp_path / "sticker_20261226_100000_ABC.webp"
    Image.new("RGB", (512, 512), "red").save(path)
    bridge = _Bridge(monkeypatch, 200)

    assert whatsapp.send_file(RECIPIENT, str(path))[0] is True
    assert bridge.payloads == [{"recipient": RECIPIENT, "media_path": str(path)}]


@pytest.mark.parametrize("status", [400, 403])
def test_send_file_reports_bridge_refusal_without_retry(monkeypatch, tmp_path, status):
    path = tmp_path / "a.webp"
    Image.new("RGB", (10, 10)).save(path)
    bridge = _Bridge(monkeypatch, status)

    success, message = whatsapp.send_file(RECIPIENT, str(path), "hi")

    assert success is False
    assert "bridge says no" in message
    assert len(bridge.payloads) == 1
