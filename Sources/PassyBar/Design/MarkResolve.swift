import SwiftUI

/// Which reference brand mark a row wears.
///
/// The panel names marks by provider key, plan id or model id (`claude`, `claudecode`,
/// `zhipu`, `githubcopilot`, `claude-sonnet-4.5`), while the reference keeps one spelling per
/// brand (`BrandKey`). This is the one table that bridges the two, so a page never has to
/// know that "GLM Coding Plan" is drawn from the `glm` mark or that two of them are letter
/// tiles in the reference.
///
/// A mark with no reference counterpart stays nil on purpose: the panel still has bundled
/// vendor artwork for those (Amazon, Google, Nous, and the rest of `Resources/Logos`), and a
/// letter tile in the wrong colour is a worse answer than the vendor's own file.
enum MarkBrand {
    /// Bundled artwork stem to reference brand.
    private static let stems: [String: BrandKey] = [
        "claude": .claude,
        "claudecode": .claude,
        "codex": .codex,
        "openai": .codex,
        "openai-api": .codex,
        "anthropic": .claude,
        "anthropic-api": .claude,
        "cursor": .cursor,
        "copilot": .githubcopilot,
        "antigravity": .antigravity,
        "cline": .cline,
        // Kiro used to be absent on purpose, because the reference only had a letter tile and
        // this app had the vendor's own icon: a violet plate with a white ghost inside it.
        // `BrandMarks` now carries the ghost traced from kiro.dev, so the plate is the thing
        // to get rid of rather than the thing to keep. A case here is what makes the path
        // answer instead of `Resources/Logos/kiro.png`, which drew a purple rounded square
        // around a ghost at a third of its size on a row that is otherwise all line art.
        "kiro": .kiro,
        "trae": .trae,
        "warp": .warp,
        // MiniMax stays unmapped on purpose. Its mark is a single path filled with a linear
        // gradient, and `BrandMarkView` fills with the ambient ink, so a case here would draw
        // a flat shape in one brand colour. The bundled `Resources/Logos/minimax.svg` keeps the
        // gradient, and a nil answer is what lets it answer.
        // Devin has no entry: the vendor's own mark now ships in `Resources/Logos/devin.svg`,
        // and the bundled file is the real artwork where the reference only had a letter tile.
        "opencode": .opencode,
        "commandcode": .commandcode,
        "gemini": .googlegemini,
        // Grok and Groq are letter tiles in the reference, but this app ships their marks,
        // and a real mark beats a letter on a row about that company.
        "xai": .grok,
        // Zhipu and GLM are the same company, and the reference draws it as a letter tile
        // because it has no path for the mark. This app ships one, so the row wears it.
        // Mapping them to nil is what lets the bundled artwork answer instead of a "G".
        "kimi": .kimi,
        // Kiro is mapped above: the ghost is a real path now, and the plate it used to sit on
        // was a background this panel never draws for any other vendor.
        "qwen": .qwen,
        "xiaomi": .xiaomi,
        "nvidia": .nvidia,
        "meta": .meta,
        "mistral": .mistralai,
        "deepseek": .deepseek,

        "openrouter": .openrouter,
        // The app's own mark, for a provider that is somebody's own endpoint rather than a
        // vendor. `notch` is the id `ModelLogo` gives it, and it has its own artwork now, so
        // the app's menu-bar bars are no longer borrowed as a provider mark.

        // Zhipu is GLM's company, and the row that carries it is "GLM Coding Plan", so this
        // mark is what the subscriptions list actually shows. It has no entry here on purpose.
        //
        // It was mapped to the reference's `.glm` letter tile, on the reasoning that the real
        // mark is a field of twenty dots that smudges at 15pt. That reasoning was about the
        // SVG, and the SVG is the one file that does not render: CoreSVG draws the dotted
        // path as fragments, so what looked like a smudge was a broken render rather than the
        // artwork. `Resources/Logos/zhipu.png` is a crisp 1024pt render of the same mark and
        // reads cleanly at row size. Absent, so the PNG answers instead of a "G".
        "custom": .custom,
    ]

    /// The reference brand for a row's mark, or nil when the reference has no path for it.
    ///
    /// Two hops because a row may hand over a brand key directly ("openrouter") or a plan and
    /// model id that has to be resolved through the family table first ("Kimi Coding Plan").
    static func brand(for mark: String) -> BrandKey? {
        if let direct = stems[mark.lowercased()] { return direct }
        guard let stem = ModelLogo.stem(for: mark, provider: mark) else { return nil }
        return stems[stem]
    }
}

extension BrandMarkView {
    /// The row's own tint: reference rows draw every vendor mark in the row's ink, one step
    /// under the title, because a page of brand colours beside a page of type reads as two
    /// legends. The custom mark keeps the reference's 86 percent.
    var rowInk: some View {
        self.foregroundStyle(.primary)
    }
}
