# Title-screen logo plate (build input)

`Title_TitleLogo_USen.png` is the artwork input for the title-screen logo
replacement. The patch builder reads it automatically; there is no separate
conversion step.

This file must stay in the repository: it is a mandatory build input, not a
scratch or private file. Removing it silently reverts the title screen of the
next build to the shipped logo.

## Required raster contract

The importer never resizes, re-colours or repairs artwork. The file must
already match the shipped texture:

- **Filename:** `Title_TitleLogo_USen.png` in this directory.
- **Container:** PNG, 8-bit RGBA (colour type 6). An indexed, greyscale or
  RGB-without-alpha file is rejected.
- **Exact size:** 1400 x 560 pixels. Any other geometry is rejected.
- **Alpha required:** the plate must keep a transparent background. A fully
  opaque plate is rejected, because the logo would be drawn as a solid
  rectangle.
- **One file for both editions:** the honourifics and no-honorifics editions
  differ only in message text and sample the same `USen` texture, so a second
  plate would create a second source of truth.

## Replacing the artwork

Replacing the file content is enough for the next build; no code change and no
cache cleanup are needed. The conversion cache key is
`SHA-256(cache version, source archive SHA-256, plate SHA-256)`, so a new plate
forces a cache miss, a re-encode and a new build identity. The manifest records
`input_sha256`, `archive_sha256` and `payload_sha256`, all of which feed the
build ID.

## Build behaviour

| Situation | Result |
|---|---|
| Plate present and valid | the shipped BC3 texture is rebuilt from it; only BC3 blocks whose pixels changed are re-encoded, every other texture and archive byte is preserved |
| Plate absent | the build keeps the shipped logo and publishes no texture archive |
| Plate present but wrong size, opaque, unreadable or not a PNG | the build fails closed and writes no overlay |
| `--title-logo PATH` | builds from an explicit plate instead of this one |
| `--no-title-logo`, or `t` in the TUI build setup | skips the plate for one build |

## Scope of this directory

This directory holds project-supplied build input only. It intentionally does
not contain extracted game textures or any other game-derived original; those
stay in the private source tree and are never committed here.
