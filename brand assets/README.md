# Passy — brand assets

The mark is three rising bars. It is the menu bar icon, and it is the same drawing at every
size — there is no second, "marketing" version, and no wordmark in this folder.

![The mark](png/passy-mark-black-256.png)

## What is here

| File | Use |
|---|---|
| `svg/passy-mark.svg` | The mark in a 13 × 13 box, centred — exactly the menu bar's placement. `fill="currentColor"`, so it takes the colour of the text around it. |
| `svg/passy-mark-tight.svg` | The same geometry with no side padding (11.4 × 13), for anywhere the surrounding layout is the box. |
| `svg/passy-mark-black.svg`, `-white.svg`, `-green.svg` | Fixed colours: black for light grounds, white for dark, green `#22C55E` for accent use. |
| `pdf/passy-mark-*.pdf` | Vector for print and for anything that wants a page (macOS apps, Figma drop-in). |
| `png/passy-mark-black-*.png` | Raster, transparent ground. Black is also the **template** image a menu bar item wants: system tinting works off alpha, so this is the file to hand `NSImage.isTemplate`. |
| `png/passy-mark-white-*.png` | For dark grounds. |
| `png/passy-mark-green-*.png` | Accent, sparingly. |

Sizes present: `15, 16, 18, 26, 30, 32, 36, 52, 64, 128, 256, 512, 1024` pixels, square.
`18` is the menu bar glyph (with `36` as its @2x); `15` and `30` are the panel row.

## Using it

- **Menu bar**: 18 pt, template rendering, alpha only. Never draw it in a colour there.
- **Panel row / list**: 15 pt, at 86% ink — the app paints it rather than shipping an asset,
  see `Sources/PassyBar/Design/PassyMark.swift`.
- **Clear space**: at least one bar width (2.6 units) on all sides.
- **Minimum size**: 13 px. Below that the corner radius closes and the bars read as dots.
- **Ground**: transparent, always. No plate, no outline, no shadow.
- **Don't**: stretch it, re-space the bars, change the radius, tilt it, or set it in type.
  The three heights are the drawing — 5, 9 and 13 of 13.
- **Wordmark**: none exists yet. Set "Passy" in the surrounding typeface next to the mark
  rather than inventing a lockup.

## Regenerating

Every file here is generated from the app's own geometry, so the menu bar and these assets
cannot drift apart:

```bash
swift Tools/brandassets.swift    # writes into "brand assets/"
```

The source of truth is `Sources/PassyBar/Design/PassyMark.swift`; `Tools/brandassets.swift`
repeats its four constants (`heights`, `barWidth`, `gap`, `corner`) and refuses to invent
anything else.

## Colours

| Name | Value | Use |
|---|---|---|
| Ink | `#000000` / `#FFFFFF` | The mark on light / dark grounds |
| Green | `#22C55E` | Accent only — never the menu bar |
