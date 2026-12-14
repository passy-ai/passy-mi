# Model vendor logos

Real vendor marks, one SVG per model family, loaded at runtime through `NSImage`'s
SVG representation (`_NSSVGImageRep`) so they stay vector at every size.

## Source

Three local sets, copied in once and committed — the app never makes a network request
for artwork:

- An in-house provider set (`alibaba`, `amazon`, `cohere`, `google`, `nousresearch`,
  `claude-code`, `codex`).
- An in-house agent set (`cursor`, `cline`, `windsurf`, `warp`, `trae`, `hermes`, `openclaw`,
  `perplexity`, `pi`, `antigravity`) and the GitHub Copilot artwork.
- The site's own brand mark, where the app had been borrowing its menu-bar glyph: `passy.png` is
  the pixel `p` from `https://passy.ai/favicon.svg` (the vendor's dark variant, extracted from the
  SVG's embedded image and cropped to its ink). The three ascending bars are this app's icon, not
  Passy's provider mark.
- The vendor's own site, where no set had the mark: `devin.svg` is Devin's favicon
  (`https://devin.ai/favicon.svg`), traced tight (`viewBox="44 66 316 316"`) so a 16pt row
  spends its pixels on the hexagons instead of the 425pt canvas' whitespace.
- `@lobehub/icons-static-svg` (MIT) via jsDelivr — the original vendor set
  (`claude`, `openai`, `gemini`, `deepseek`, `zhipu`, `qwen`, `meta`, `mistral`, `grok`,
  `xai`, `nvidia`, `kimi`, `minimax`, `bytedance`, `ling`, `ibm`, `muse`, …).

Chosen over the SF-Symbol-plus-coloured-tile approach used previously because that one
rendered the letter `B` on all thirteen Bedrock rows: the badge was keyed off the
*provider* (`aws-bedrock`), a value identical across the list, so it distinguished
nothing. Keying off the **model** is the axis the list is actually scanned by.

## Edit rules

- **Do not minify.** CoreSVG cannot parse compressed arc flags — `a14.1 14.1 0 01-4.4`
  (large-arc and sweep written against the next number) makes it log "A/a command was
  given the wrong number of floats" and silently drop the segment. Gemini's spark
  collapsed to a 9x6 dot this way. If a logo ever renders as a speck, check for that
  form first rather than rewriting the path.
- **No `width`/`height`, only `viewBox`.** A fixed size makes `NSImage` report it and
  breaks `.scaledToFit()`. `ModelLogo.image(for:)` also forces a 24x24 size at load,
  because a viewBox-only SVG otherwise reports 1x1.
- **`currentColor` must be substituted.** It only resolves in a web page; standalone it
  paints black, which is invisible on this panel. Faces that were `currentColor` are
  `#FFFFFF`.
- Brand colours are kept deliberately: colour appears nowhere else in the panel, so the
  logos are the only saturated marks besides the trace chart.
- **Marks with no brand colour are templates.** Anything that ships only white or only
  black artwork disappears on one of the two appearances — white on the light panel, black
  on the dark one. Those files are listed in `ModelLogo.monochrome` and drawn as template
  images, so the view tints them with the panel's ink instead of the artwork's own fill.
  `kimi` is in that set despite having a blue: its white disc vanished on the light theme
  and left a floating letter.
- **Every canvas is square and tight.** `viewBox` is rewritten so the artwork's own box is
  centred and scaled to fill a square (see `Tools/logofit.swift`). Without it a mark drawn
  on 24x24 with 16pt of ink reads as a speck next to one that uses the whole box, and the
  identity column looks broken rather than varied. The rewrite is verified by re-measuring
  the ink and reverted when it does not improve, because CoreSVG silently drops segments
  it cannot parse. 
- **The Copilot artwork is the solid mark, not the outline.** At 15pt the outline version's
  strokes fill in and read as a robot face; the solid helmet keeps its two lenses and
  grille.
- **Provider accounts share this table.** The Providers page keys its rows by the same
  lookup, with separators stripped first so `opencode-go` and `GitHub Copilot` match
  `opencode` and `copilot`. An account whose brand has no artwork (`passy`) keeps a
  monogram; a vendor mark would be a claim about what the account resells.

## Verifying a new logo

Render it and measure ink coverage rather than eyeballing 16pt rows — a broken path
often still shows *something*:

```
swiftc -O Tools/logocheck.swift -o /tmp/logocheck && /tmp/logocheck
```

Healthy marks land in roughly 18–54% coverage with a bounding box of at least 24x24 of
64. A mark under ~8% is almost certainly a parse failure.

## Coverage

Present (41): claude, claudecode, openai, gemini, google, deepseek, zhipu (GLM), qwen,
alibaba, meta (Llama), mistral, grok, xai, nvidia (Nemotron), kimi (Moonshot), minimax,
bytedance (Seed), ling (InclusionAI), ibm (Granite), muse, nous (Hermes), cohere,
cursor, cline, windsurf, warp, trae, antigravity, openclaw, perplexity, pi, codex,
opencode, commandcode, openrouter, groq, copilot, amazon (Bedrock/Nova), hermes,
xiaomi (MiMo), langsmith — plus `langfuse.png`, the one bitmap, masked to ink at draw
time because its braid is red and blue by design.

## The Connections page

The web prototype's provider list falls back to letter tiles for GLM, Grok and Groq,
because those three were the marks it could not source. This bundle has all three, so
the native page uses them — `zhipu` for GLM (Z.ai is Zhipu's brand, and the README has
called this file "zhipu (GLM)" all along), `grok` for Grok, `groq` for Groq. A letter
tile on a row that is the choice between vendors is a placeholder wearing a brand's
name; the file was already here.

## Auditing them

Every mark any designed page can draw is on one sheet, with the row name beside it:

```
Scripts/build.sh
./build/PassyBar.app/Contents/MacOS/PassyBar --snapshot /tmp/marks.png --marks --theme light
```

The last section lists **every bundled file** by name, so a new logo can be checked
without wiring it into a page first, and an empty cell is a mark with no artwork. Run
it in both appearances: a mark that ships only white artwork disappears on light.

Falling back to a monogram because no artwork was sourced: mimo, inkling.

`ModelLogo` resolves them from a model id or a provider/plan name, so the same file
serves both the Models page (per-token) and the Providers page (subscription and
usage-based). Agent names win over the vendor prefixes they resemble — `Claude Code`
is not plain Claude, and `Codex` is not the OpenAI parent it descends from.
