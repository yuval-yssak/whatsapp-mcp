"""Image conversion for WhatsApp stickers and WebP pictures."""

import io
from collections.abc import Callable, Iterable, Iterator

from PIL import Image, ImageOps

# Limits from https://github.com/WhatsApp/stickers/blob/main/Android/README.md
STICKER_SIZE = (512, 512)
MAX_STATIC_BYTES = 100 * 1000
MAX_ANIMATED_BYTES = 500 * 1000
MIN_FRAME_MS = 8
MAX_ANIMATION_MS = 10_000

_QUALITIES = (90, 75, 60, 45, 30, 15, 5)
# Shortest frame kept, tried in turn: 25 fps, then lower rates if still too big.
_FRAME_STEPS_MS = (40, 80, 160, 320)


class ConversionError(Exception):
    """The image can't be converted; the message is meant for the user."""


def _open(path: str, formats: tuple[str, ...]) -> Image.Image:
    try:
        return Image.open(path, formats=formats)
    except Image.DecompressionBombError as e:
        raise ConversionError("Image is too large to convert") from e
    except OSError as e:
        raise ConversionError(f"Not a readable {', '.join(formats)} file") from e


def _is_animated(im: Image.Image) -> bool:
    return getattr(im, "n_frames", 1) > 1


def _frames(im: Image.Image) -> Iterator[tuple[Image.Image, int]]:
    # An animated PNG may carry a fallback picture that isn't part of the animation.
    start = 1 if getattr(im, "default_image", False) else 0
    total = 0
    for index in range(start, im.n_frames):
        im.seek(index)
        im.load()
        # Players show frames without a duration for about 100 ms.
        duration = max(int(im.info.get("duration") or 100), MIN_FRAME_MS)
        total += duration
        if total > MAX_ANIMATION_MS:
            raise ConversionError("Animation is longer than WhatsApp's 10 second sticker limit")
        yield im, duration


def _fit(im: Image.Image) -> Image.Image:
    """Scale to fit the sticker canvas, centered on transparent padding."""
    fitted = ImageOps.contain(im.convert("RGBA"), STICKER_SIZE, Image.Resampling.LANCZOS)
    canvas = Image.new("RGBA", STICKER_SIZE, (0, 0, 0, 0))
    canvas.paste(fitted, ((STICKER_SIZE[0] - fitted.width) // 2, (STICKER_SIZE[1] - fitted.height) // 2))
    return canvas


def _merge_short_frames(
    frames: Iterable[tuple[Image.Image, int]],
    min_ms: int,
    convert: Callable[[Image.Image], Image.Image] = lambda frame: frame,
) -> list[tuple[Image.Image, int]]:
    """Drop frames that follow one shown for less than min_ms, keeping the total duration."""
    kept: list[tuple[Image.Image, int]] = []
    for frame, duration in frames:
        if kept and kept[-1][1] < min_ms:
            kept[-1] = (kept[-1][0], kept[-1][1] + duration)
        else:
            kept.append((convert(frame), duration))
    return kept


def _encode(frames: list[tuple[Image.Image, int]], quality: int) -> bytes:
    out = io.BytesIO()
    options = {"format": "WEBP", "quality": quality, "alpha_quality": quality, "method": 4}
    if len(frames) > 1:
        options |= {
            "save_all": True,
            "append_images": [frame for frame, _ in frames[1:]],
            "duration": [duration for _, duration in frames],
            "loop": 0,
        }
    frames[0][0].save(out, **options)
    return out.getvalue()


def _size_limit(frames: list[tuple[Image.Image, int]]) -> int:
    return MAX_ANIMATED_BYTES if len(frames) > 1 else MAX_STATIC_BYTES


def _compress(frames: list[tuple[Image.Image, int]]) -> bytes | None:
    """Encode at the best quality that fits WhatsApp's limit, or return None."""
    limit = _size_limit(frames)
    # Encoding animations is slow, so give up early if even the worst quality is
    # too big, and bisect the rest.
    best = _encode(frames, _QUALITIES[-1])
    if len(best) > limit:
        return None
    low, high = 0, len(_QUALITIES) - 1  # high is known to fit
    while low < high:
        middle = (low + high) // 2
        data = _encode(frames, _QUALITIES[middle])
        if len(data) <= limit:
            best, high = data, middle
        else:
            low = middle + 1
    return best


def _already_valid(path: str, im: Image.Image) -> bytes | None:
    """Return the file unchanged if it is already a sticker, to avoid re-compressing it."""
    if im.format != "WEBP" or im.size != STICKER_SIZE:
        return None
    limit = MAX_STATIC_BYTES
    if _is_animated(im):
        limit = MAX_ANIMATED_BYTES
        total = 0
        for index in range(im.n_frames):
            im.seek(index)
            im.load()
            duration = im.info.get("duration") or 0
            total += duration
            if duration < MIN_FRAME_MS or total > MAX_ANIMATION_MS:
                return None
    with open(path, "rb") as f:
        data = f.read()
    return data if len(data) <= limit else None


def make_sticker(path: str) -> bytes:
    """Convert a PNG, JPEG or WebP file to a WhatsApp sticker. Animation is kept."""
    with _open(path, ("PNG", "JPEG", "WEBP")) as im:
        try:
            if data := _already_valid(path, im):
                return data
            if _is_animated(im):
                # Merge while reading, so a high frame rate can't fill memory.
                frames = _merge_short_frames(_frames(im), _FRAME_STEPS_MS[0], _fit)
            else:
                frames = [(_fit(ImageOps.exif_transpose(im)), 0)]
        except (OSError, SyntaxError, ValueError, Image.DecompressionBombError) as e:
            raise ConversionError(f"Could not read image: {e}") from e

    # Most images fit at the best quality, so try that before searching.
    data = _encode(frames, _QUALITIES[0])
    if len(data) <= _size_limit(frames):
        return data
    for min_ms in _FRAME_STEPS_MS if len(frames) > 1 else (0,):
        if data := _compress(_merge_short_frames(frames, min_ms)):
            return data
    raise ConversionError("Could not compress the image to WhatsApp's sticker size limit")


def webp_to_picture(path: str) -> bytes:
    """Convert a WebP picture to JPEG, or PNG if it uses transparency."""
    with _open(path, ("WEBP",)) as im:
        if _is_animated(im):
            raise ConversionError("Animated WebP can't be sent as a picture; use send_sticker to send it as a sticker")
        try:
            icc_profile = im.info.get("icc_profile")
            picture = ImageOps.exif_transpose(im)
            out = io.BytesIO()
            if picture.mode == "RGBA" and picture.getchannel("A").getextrema()[0] < 255:
                picture.save(out, "PNG", icc_profile=icc_profile)
            else:
                picture.convert("RGB").save(out, "JPEG", quality=92, icc_profile=icc_profile)
            return out.getvalue()
        except (OSError, ValueError, Image.DecompressionBombError) as e:
            raise ConversionError(f"Could not convert WebP picture: {e}") from e
