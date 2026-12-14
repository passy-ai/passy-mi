import AppKit
import SwiftUI

/// The real vendor logo for a model, loaded from the bundle as SVG.
///
/// An earlier pass drew vendor marks out of SF Symbols and occupied a coloured
/// tile, on the reasoning that brand artwork is trademarked and cannot be
/// redistributed. That produced the letter "B" on every row of the catalogue,
/// because the badge keyed off the *provider* (`aws-bedrock`) rather than the
/// model — thirteen identical tiles distinguishing nothing. Real logos both
/// identify the vendor and remove the invented colour that duplicated the chart's
/// palette.
///
/// SVG is loaded through `NSImage`'s SVG representation, so the artwork stays
/// vector: the same file is crisp at a 15pt row mark and at any future hero size.
enum ModelLogo {

    /// Model-id prefix -> logo file stem in `Resources/Logos`.
    ///
    /// Ordered longest-first where prefixes overlap (`chatglm` before `glm`), and
    /// matched on the last path component because gateways prefix ids
    /// (`anthropic/claude-…`).
    private static let families: [(prefixes: [String], logo: String?)] = [
        // Agent and coding-assistant marks, sourced from the in-house logo sets.
        // They sit before the model families because an agent's name is a model id's
        // prefix often enough to matter: "Claude Code" must not read as plain Claude,
        // and "Codex" must not read as the OpenAI parent it descends from.
        (["claudecode"], "claudecode"),
        (["cursor"], "cursor"),
        (["cline"], "cline"),
        (["windsurf"], "windsurf"),
        (["warp"], "warp"),
        (["trae"], "trae"),
        (["antigravity"], "antigravity"),
        (["openclaw"], "openclaw"),
        (["perplexity", "pplx", "sonar"], "perplexity"),
        (["cohere", "commandr", "commanda"], "cohere"),
        (["nous", "hermes"], "nous"),
        (["alibaba"], "alibaba"),
        (["codex"], "codex"),
        // Infrastructure and plain-language vendors: the Providers page names the plan
        // ("AWS Bedrock", "Google AI Pro") where a model row names the model, and both
        // have to resolve to artwork or that page reads as a column of letters.
        // The file this used to point at is AWS Nova's mark, not Amazon's: `aws-bedrock`
        // models were drawing a star that reads as Anthropic's. Only Nova claims it now, and
        // the rest of the AWS path has no artwork, so it wears the app's own mark.
        (["nova"], "nova"),
        (["google"], "google"),
        (["pi"], "pi"),
        (["claude", "anthropic"], "claude"),
        (["openai", "gpt", "chatgpt", "o1", "o3", "o4", "davinci", "text-embedding"], "openai"),
        (["gemini", "gemma", "palm", "imagen"], "gemini"),
        (["deepseek"], "deepseek"),
        (["chatglm", "glm", "zhipu"], "zhipu"),
        // Kiro is AWS's agent IDE, and the vendor's own icon ships in this folder. It had no
        // family at all, so every row that named Kiro fell through to a monogram or to the
        // reference's letter tile while the artwork sat unread beside this table.
        (["kiro"], "kiro"),
        (["qwen", "qwq", "qwen-vl"], "qwen"),
        (["llama", "meta"], "meta"),
        (["mistral", "magistral", "codestral", "devstral", "pixtral"], "mistral"),
        (["grok"], "grok"),
        (["xai"], "xai"),
        (["nvidia", "nemotron"], "nvidia"),
        (["kimi", "moonshot"], "kimi"),
        (["minimax"], "minimax"),
        (["seed", "bytedance", "doubao"], "bytedance"),
        (["ling", "inclusion"], "ling"),
        (["granite", "ibm"], "ibm"),
        (["muse"], "muse"),
        // No artwork sourced. Listed explicitly so the fallback is a deliberate
        // answer rather than an accident of the table missing an entry.
        (["xiaomi", "mimo"], "xiaomi"),
        // The app's own gateway. It is somebody's own endpoint rather than a vendor, so it
        // wears the same mark the Custom row does. It used to resolve to Claude, because
        // "passy" sat in that family's prefix list, and every model routed through it was
        // credited to Anthropic.
        (["passy", "notch"], "passy"),
        (["inkling", "nemotron-4"], nil),
        // Provider accounts, not model families: these appear on the Providers page, where
        // the row is a plan or a gateway rather than a vendor's model. `opencode-go` and
        // `commandcode` are the aliases this app's own gateway uses, so they arrive with
        // hyphens that the normaliser strips.
        (["githubcopilot", "copilot"], "copilot"),
        (["devin"], "devin"),
        (["openrouter"], "openrouter"),
        (["groq"], "groq"),
        (["opencode"], "opencode"),
        (["commandcode"], "commandcode"),
        // Trace stores: the Connections page lists them, and each wears its own mark.
        (["langsmith"], "langsmith"),
    ]

    /// The logo id the custom row carries, so the panel can draw the app's own mark for a
    /// provider that has no vendor artwork to show.
    static let customMark = "notch"

    /// Marks that ship without their own colour, drawn as a template so the panel can tint
    /// them: white artwork on a white theme is invisible, and these brands are monochrome
    /// to begin with (a tinted neutral is closer to their identity than an invented colour).
    private static let monochrome: Set<String> = [
        "antigravity", "cline", "codex", "commandcode", "copilot", "cursor",
        "grok", "groq", "hermes", "ibm", "kimi", "muse", "nous", "nova", "openai",
        "opencode", "perplexity", "pi", "trae", "warp", "windsurf", "xai",
    ]

    //
    // Several of these carry white artwork (`openai`, `grok`, `xai`, `groq`, `ibm`,
    // `opencode`, `kimi`, `amazon`): drawn on their vendors' own dark sites, so the white
    // disappears on a white panel and the row looks empty. Kimi was a lone blue dot. They
    // are listed here so the panel paints them in its own ink — a silhouette you can see is
    // a better trade than a mark that is three-quarters missing.

    /// Decoded images, keyed by stem.
    ///
    /// Decoding an SVG costs a parse, and a 95-row catalogue would otherwise redo it
    /// on every redraw. Views are main-actor, so no locking is needed.
    @MainActor private static var cache: [String: NSImage] = [:]

    /// Monochrome marks already tinted, keyed by stem and colour.
    @MainActor private static var tinted: [String: NSImage] = [:]

    /// Every stem that has artwork in the bundle, so a page can ask what exists rather than
    /// assume. Read once: the folder is fixed at build time.
    @MainActor
    static var bundledStems: [String] {
        if let hit = bundledCache { return hit }
        let names = (Bundle.main.urls(forResourcesWithExtension: "svg", subdirectory: "Logos") ?? [])
            .map { $0.deletingPathExtension().lastPathComponent }
        bundledCache = names
        return names
    }

    @MainActor private static var bundledCache: [String]?

    /// File stem for `model`, or nil when no artwork is available.
    static func stem(for model: String, provider: String) -> String? {
        let raw = model.split(separator: "/").last.map(String.init) ?? model
        // `opencode-go`, `GitHub Copilot`, `aws-bedrock` all reach here as provider or plan
        // names rather than model ids; stripping the separators is what lets one prefix
        // table match "GitHub Copilot" to the copilot mark without a second lookup.
        let name = raw.lowercased().filter { $0.isLetter || $0.isNumber }
        for family in families
        where family.prefixes.contains(where: { name.hasPrefix($0) }) {
            return family.logo
        }
        return nil
    }

    /// The artwork itself, uncoloured, for a caller that wants SwiftUI's template
    /// rendering rather than a baked tint.
    @MainActor
    static func artwork(for stem: String) -> NSImage? { image(for: stem) }

    static func isMonochrome(_ stem: String) -> Bool {
        monochrome.contains(stem)
    }

    /// Marks that `alwaysTint` must leave in their own colours.
    ///
    /// `alwaysTint` exists so the Cards page can list what a card may spend in one ink column,
    /// and it is right for a mark whose shape carries it. These two are not: Kiro is a white
    /// ghost on a violet plate and Z.ai is a blue field of dots, so flattening them to one ink
    /// leaves a white blob and a grey scatter. The shape and the colour are the same
    /// information here, so the colour stays even in the column that flattens the rest.
    static func keepsColour(_ stem: String) -> Bool {
        // Zhipu is no longer here. Its PNG is a colour render of the twenty dots, and the
        // panel it sits on draws line art in one ink: a blue mark among white ones reads as a
        // different kind of row rather than as GLM. The tint is painted from the artwork's
        // alpha, so the dots keep their shape and lose only the colour.
        ["kiro"].contains(stem)
    }

    /// The image, or nil when this model has no bundled artwork.
    /// The mark in `tint` when it has no colour of its own.
    ///
    /// The tint is painted here rather than left to `.renderingMode(.template)`. That
    /// modifier behaves differently in a live window and under `ImageRenderer`: the same
    /// white artwork came out correctly tinted in every capture and stayed white on a white
    /// panel in the running app, which is the difference between "the logos are fine" and
    /// "half the Providers page has no logos". Painting the pixels leaves no room for the
    /// renderer to disagree.
    /// `alwaysTint` paints a mark that has colours of its own. The Cards page uses it for
    /// every provider, because a card lists what it may spend in one ink column — a page of
    /// brand colours there reads as a legend rather than as a key.
    @MainActor
    static func image(for stem: String, tint: NSColor? = nil, alwaysTint: Bool = false) -> NSImage? {
        guard let base = image(for: stem) else { return nil }
        guard let tint, !keepsColour(stem), alwaysTint || isMonochrome(stem) else { return base }

        let key = stem + "|" + colourKey(tint)
        if let hit = tinted[key] { return hit }

        let tintedImage = NSImage(size: base.size, flipped: false) { rect in
            tint.set()
            rect.fill()
            base.draw(in: rect, from: .zero, operation: .destinationIn, fraction: 1.0)
            return true
        }
        tintedImage.isTemplate = false
        tinted[key] = tintedImage
        return tintedImage
    }

    /// A stable cache key for a colour, in sRGB so two theme tokens that resolve to the same
    /// pixel do not each get their own copy of the artwork.
    private static func colourKey(_ colour: NSColor) -> String {
        let srgb = colour.usingColorSpace(.sRGB) ?? colour
        return String(
            format: "%.3f-%.3f-%.3f-%.3f",
            srgb.redComponent, srgb.greenComponent, srgb.blueComponent, srgb.alphaComponent
        )
    }

    /// Stems whose PNG is the usable file even though an SVG of the same name ships.
    ///
    /// Z.ai's mark is a field of twenty dots, and CoreSVG draws that path as loose fragments
    /// rather than discs. The SVG beside it is not a fallback for a broken PNG, it is the
    /// broken file; the PNG is a 1024pt render of the same artwork and is what the row should
    /// draw. Rendering both to 200pt is how the two were told apart.
    private static let preferPNG: Set<String> = ["zhipu"]

    @MainActor
    private static func image(for stem: String) -> NSImage? {
        if let hit = cache[stem] { return hit }
        // SVG first, because a vector mark stays crisp at every size, except where the vector
        // is the file that does not render.
        let vector = Bundle.main.url(forResource: stem, withExtension: "svg", subdirectory: "Logos")
        let bitmap = Bundle.main.url(forResource: stem, withExtension: "png", subdirectory: "Logos")
        let url = preferPNG.contains(stem) ? (bitmap ?? vector) : (vector ?? bitmap)
        guard let url, let image = NSImage(contentsOf: url) else { return nil }
        // viewBox-only SVGs report a 1x1 size, which makes `.resizable()` collapse
        // the aspect ratio. Every file here is authored on a square 24x24 canvas.
        image.size = NSSize(width: 24, height: 24)
        // Template images take their colour from the view, which is the only way a
        // monochrome mark stays legible in both the dark and the light appearance.
        image.isTemplate = isMonochrome(stem)
        cache[stem] = image
        return image
    }
}

/// A model's logo at a fixed footprint, so text aligns whether the mark beneath it
/// is wide (OpenAI) or narrow (Claude).
struct ModelLogoView: View {
    @Environment(\.passyTheme) private var theme
    var model: String
    var provider: String
    var size: CGFloat = 16

    var body: some View {
        let stem = ModelLogo.stem(for: model, provider: provider)
        let monochrome = stem.map { ModelLogo.isMonochrome($0) } ?? false
        Group {
            // A provider with no vendor artwork of its own — the custom row, and any
            // connection added under an arbitrary slug — wears the app's own mark. It is
            // the one mark in the set that says "somewhere you pointed us", and it is the
            // same drawing as the menu bar item, so the two read as the same product.
            if model == ModelLogo.customMark {
                PassyMarkView(size: size)
            } else if let stem, let image = ModelLogo.image(
                for: stem, tint: monochrome ? NSColor(Passy.ink(theme, 0.86)) : nil
            ) {
                Image(nsImage: image)
                    .renderingMode(.original)
                    .resizable()
                    .interpolation(.high)
                    .scaledToFit()
                    .foregroundStyle(Passy.ink(theme, 0.86))
            } else {
                // No artwork: a monogram is still better than a blank gap, and it
                // keeps the identity column's width stable.
                Text(monogram)
                    .font(.system(size: size * 0.66, weight: .semibold, design: .rounded))
                    .foregroundStyle(Passy.ink(theme, 0.62))
            }
        }
        .frame(width: size, height: size)
        .accessibilityHidden(true)
    }

    private var monogram: String {
        let name = model.split(separator: "/").last.map(String.init) ?? model
        return String(name.prefix(1)).uppercased()
    }
}
