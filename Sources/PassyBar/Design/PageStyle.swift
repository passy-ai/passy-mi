import AppKit
import QuartzCore
import SwiftUI

/// The first view under a page's tools. The panel opens each page here, with its tools
/// above as real scroll content, when the person asks to scroll up for them.
enum PageScrollAnchor {
    static func content(for tab: Tab) -> String {
        "passy.page.content.\(tab.rawValue)"
    }
}

/// The tokens and controls the designed pages share.
///
/// Cards and Settings come from the same web prototype (`app/globals.css` and the
/// `page-name.md` briefs beside it), so their surfaces, switches, buttons and type sizes
/// are not two similar systems — they are one. Putting them here means a section on
/// Settings and a card on Cards cannot drift into two slightly different greys.
///
/// The values are the prototype's, not this app's older palette: a near-match in the
/// previous tokens would look like a different page that happens to be about the same
/// thing.
enum PageStyle {
    static func ink(_ theme: Passy.Theme?) -> Color {
        Passy.isLight(theme) ? Color(hex: 0x1A1A1A) : Color(hex: 0xF2F2F2)
    }

    static func onInk(_ theme: Passy.Theme?) -> Color {
        Passy.isLight(theme) ? .white : Color(hex: 0x0A0A0A)
    }

    static func muted(_ theme: Passy.Theme?) -> Color {
        // Glass sits on a mid-tone material rather than a near-black surface, so the dark
        // mode grey loses about a stop of contrast on it.
        if theme == .glass { return Color(hex: 0xB2B2B2) }
        return Passy.isLight(theme) ? Color(hex: 0x7C7C7C) : Color(hex: 0x999999)
    }

    /// A raised layer — a card, a settings section — at 60%, so the panel stays one surface
    /// with things resting on it rather than a stack of second panels.
    ///
    /// Glass is the exception, and it is a question of which way "raised" points. On an
    /// opaque panel, 60% of #1A1A1A is *lighter* than the surface under it, which is what
    /// makes a card read as lifted. Behind glass the surface is a translucent material
    /// sampling the desktop, so the same black wash lands *darker* than the panel — a hole
    /// rather than a card. On glass the card is a wash of light instead: the direction
    /// macOS gives every material-backed group.
    static func card(_ theme: Passy.Theme?) -> Color {
        if theme == .glass { return Color.white.opacity(0.07) }
        return (Passy.isLight(theme) ? Color(hex: 0xF2F2F2) : Color(hex: 0x1A1A1A)).opacity(0.6)
    }

    /// A tooltip's own surface: the card tone at full opacity, because a hover card drawn in
    /// the 60% card wash lets the row it is describing read straight through it.
    static func solidCard(_ theme: Passy.Theme?) -> Color {
        // Opaque on purpose — a tooltip that lets the row it describes read through it is
        // not a tooltip — but matched to the material on glass instead of to the near-black
        // surface: #1F1F1F over frosted dark is a hole, #2A2A2F is a card.
        if theme == .glass { return Color(hex: 0x2A2A2F) }
        return Passy.isLight(theme) ? Color(hex: 0xF2F2F2) : Color(hex: 0x1F1F1F)
    }

    static func rule(_ theme: Passy.Theme?) -> Color {
        if theme == .glass { return Color.white.opacity(0.10) }
        return Passy.isLight(theme) ? Color(hex: 0xE7E7E7) : Color.white.opacity(0.08)
    }

    static func fill(_ theme: Passy.Theme?) -> Color {
        Passy.isLight(theme) ? Color.black.opacity(0.05) : Color.white.opacity(0.09)
    }

    static func fillStrong(_ theme: Passy.Theme?) -> Color {
        Passy.isLight(theme) ? Color.black.opacity(0.11) : Color.white.opacity(0.16)
    }

    /// A chip is a control resting on the surface, and on glass an opaque one is a hole cut
    /// in the material: the filter row read as solid black pills floating on the desktop.
    static func chip(_ theme: Passy.Theme?) -> Color {
        // 0.11 against a hover fill of 0.09, so a chip still answers the pointer.
        if theme == .glass { return Color.white.opacity(0.11) }
        return Passy.isLight(theme) ? Color(hex: 0xF5F5F5) : Color(hex: 0x1F1F1F)
    }

    static func track(_ theme: Passy.Theme?) -> Color {
        if theme == .glass { return Color.white.opacity(0.12) }
        return Passy.isLight(theme) ? Color(hex: 0xE4E4E4) : Color.white.opacity(0.10)
    }

    static func green(_ theme: Passy.Theme?) -> Color {
        Passy.isLight(theme) ? Color(hex: 0x3F9A5A) : Color(hex: 0x75B383)
    }

    /// The state that needs an action but is not an error yet: a connection whose key the
    /// gateway cannot read is one edit away from working. Same tone as the meter's middle
    /// band, because it is the same kind of "not now, but soon".
    static func amber(_ theme: Passy.Theme?) -> Color {
        Passy.amber
    }

    /// The label on a dimmed ink plate. In light mode `onInk` is white and still reads on
    /// grey; in dark mode it is near-black, which disappears into the same grey — so the
    /// dark label is the light one at low alpha instead.
    static func disabledInk(_ theme: Passy.Theme?) -> Color {
        Passy.isLight(theme) ? Color.white.opacity(0.9) : Color.white.opacity(0.4)
    }

    static let danger = Color(hex: 0xDC2626)
}

/// SF Symbols at the weight the prototype's stroked icons use: 2.1–2.6 units, never a
/// heavier glyph in a row of lighter ones.
struct PageGlyph: View {
    var symbol: String
    var size: CGFloat
    var weight: Font.Weight

    init(symbol: String, size: CGFloat = 12, weight: Font.Weight = .medium) {
        self.symbol = symbol
        self.size = size
        self.weight = weight
    }

    var body: some View {
        // The reference draws its chrome with lucide, so a name that has a counterpart is
        // drawn from the reference's own geometry; the rest keep their symbol.
        if let icon = LucideIcon(systemName: symbol) {
            LucideGlyph(icon: icon, size: size, stroke: 2.2)
        } else {
            Image(systemName: symbol)
                .font(.system(size: size, weight: weight))
        }
    }
}

/// The app's one switch: 34 by 20, a 16pt knob inset 2 — an iOS-style switch, not a
/// checkbox, because a row here says "this is allowed" rather than "this is ticked".
struct PageSwitch: View {
    @Environment(\.passyTheme) private var theme
    var on: Bool
    var onChange: (Bool) -> Void

    var body: some View {
        Button { onChange(!on) } label: {
            ZStack(alignment: on ? .trailing : .leading) {
                Capsule()
                    .fill(on ? PageStyle.green(theme) : PageStyle.track(theme))
                    .frame(width: 34, height: 20)
                Circle()
                    .fill(.white)
                    .frame(width: 16, height: 16)
                    .shadow(color: .black.opacity(0.3), radius: 1, y: 1)
                    .padding(2)
            }
            .frame(width: 34, height: 20)
            .animation(.easeOut(duration: 0.15), value: on)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
    }
}

/// The same drawing with no tap: a retired card, or a section the reader may not change,
/// reads its state rather than being driven.
struct ReadonlySwitch: View {
    @Environment(\.passyTheme) private var theme
    var on: Bool

    var body: some View {
        ZStack(alignment: on ? .trailing : .leading) {
            Capsule()
                .fill(on ? PageStyle.green(theme) : PageStyle.track(theme))
                .frame(width: 34, height: 20)
            Circle()
                .fill(.white)
                .frame(width: 16, height: 16)
                .shadow(color: .black.opacity(0.3), radius: 1, y: 1)
                .padding(2)
        }
        .frame(width: 34, height: 20)
    }
}

/// One small control beside a title: 20 by 20, a 12pt glyph, quiet until hovered.
struct PageIconButton: View {
    @Environment(\.passyTheme) private var theme
    var symbol: String
    var help: String
    var tint: Color?
    var size: CGFloat = 12
    var weight: Font.Weight = .regular
    var rotation: Angle = .zero
    /// The tile, which is also the row's height wherever the row is a title's.
    var side: CGFloat = 20
    var action: () -> Void

    @State private var hovering = false

    var body: some View {
        Button(action: action) {
            PageGlyph(symbol: symbol, size: size, weight: weight)
                .foregroundStyle(hovering ? PageStyle.ink(theme) : (tint ?? PageStyle.muted(theme)))
                .frame(width: side, height: side)
                .background(
                    hovering ? PageStyle.fill(theme) : .clear,
                    in: RoundedRectangle(cornerRadius: 5, style: .continuous)
                )
                .rotationEffect(rotation)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .help(help)
    }
}

/// A section's act: 26 high, radius 6, 11pt medium, and **only as wide as its words**.
///
/// A fill that spans a section reads as a field you could type into rather than a button
/// you could press, which is why every act on Settings is right-aligned and hugging.
struct PageButton: View {
    @Environment(\.passyTheme) private var theme

    enum Weight {
        /// A quiet plate: Export, Start onboarding, and the filled acts generally.
        case filled
        /// Text only until hovered: New key, Cancel.
        case ghost
        /// A quiet plate that turns red under the pointer: Reset data at rest.
        case dangerGhost
        /// The one red fill, and only after a deliberate press.
        case danger
    }

    var title: String
    var symbol: String?
    var weight: Weight = .filled
    var trailingSymbol: String?
    var action: () -> Void

    @State private var hovering = false

    private var background: Color {
        switch weight {
        case .filled: hovering ? PageStyle.fillStrong(theme) : PageStyle.fill(theme)
        case .ghost: hovering ? PageStyle.fill(theme) : .clear
        case .dangerGhost: hovering ? PageStyle.fillStrong(theme) : PageStyle.fill(theme)
        case .danger: PageStyle.danger.opacity(hovering ? 0.85 : 1)
        }
    }

    private var foreground: Color {
        switch weight {
        case .filled: PageStyle.ink(theme)
        case .ghost: hovering ? PageStyle.ink(theme) : PageStyle.muted(theme)
        case .dangerGhost: hovering ? PageStyle.danger : PageStyle.muted(theme)
        case .danger: .white
        }
    }

    var body: some View {
        Button(action: action) {
            HStack(spacing: 4) {
                if let symbol {
                    PageGlyph(symbol: symbol, size: 12, weight: .medium)
                }
                Text(title)
                    .font(.system(size: 11, weight: weight == .danger ? .semibold : .medium))
                if let trailingSymbol {
                    PageGlyph(symbol: trailingSymbol, size: 11, weight: .medium)
                        .foregroundStyle(PageStyle.muted(theme))
                }
            }
            .foregroundStyle(foreground)
            .frame(height: 26)
            .padding(.horizontal, weight == .ghost ? 8 : 10)
            .background(background, in: RoundedRectangle(cornerRadius: 6))
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
    }
}

/// The section grammar both designed pages use, in the order that never varies:
/// **what this is** (a 10pt label), **what it does** (a sentence), then the control.
///
/// The sentence sits under the heading and above the thing it explains — never under the
/// button it describes. It is the pages' most consistent rule and the easiest to break
/// while tidying.
struct PageSection<Content: View, Accessory: View>: View {
    @Environment(\.passyTheme) private var theme
    var label: String
    var sentence: String
    /// A control that belongs to the label's own line rather than to a row of its own.
    var accessory: Accessory
    var content: Content

    /// A section of a label, a sentence and its rows.
    init(
        label: String,
        sentence: String,
        @ViewBuilder content: () -> Content
    ) where Accessory == EmptyView {
        self.label = label
        self.sentence = sentence
        self.accessory = EmptyView()
        self.content = content()
    }

    /// A section whose setting is a value you read at a glance, like the shortcut it is
    /// currently on. The control sits on the label's line, not under it: a row holding one
    /// word and one chip spent a whole row's height saying what the label had already said.
    init(
        label: String,
        sentence: String,
        @ViewBuilder accessory: () -> Accessory,
        @ViewBuilder content: () -> Content
    ) {
        self.label = label
        self.sentence = sentence
        self.accessory = accessory()
        self.content = content()
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 8) {
                Text(label)
                    .font(.system(size: 9.5))
                    .tracking(0.25)
                    .foregroundStyle(PageStyle.muted(theme))

                // Empty for the sections with no accessory, which is most of them: the
                // spacer and a zero-sized view draw exactly the label they drew before.
                Spacer(minLength: 0)
                accessory
            }

            Text(sentence)
                .font(.system(size: 10))
                .lineSpacing(2)
                .foregroundStyle(PageStyle.muted(theme))
                .fixedSize(horizontal: false, vertical: true)
                .padding(.top, 3)

            content
                .padding(.top, 5)
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 8)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(PageStyle.card(theme), in: RoundedRectangle(cornerRadius: 14, style: .continuous))
    }
}

/// A provider mark in the page's own ink.
///
/// The designed pages list what a key may spend, model by model and card by card, so every
/// mark is monochrome: brand colours at 15pt, fourteen rows deep, read as a legend nobody
/// asked for.
/// The row header every page draws: a provider mark, the name beside it, one line of detail
/// under it. Three pages carried the same numbers in three files, and one had already drifted
/// to 13.5 — so the numbers live here, once, and a page that wants a different size has to say
/// why in the one place it is visible.
enum PageRowMetrics {
    /// The mark's box. Every brand image is scaled to fit inside it. The reference draws it
    /// at 16 beside a 13pt title, which is a hair large once the artwork lands: at 15 the
    /// name reads first and the mark still sits level with it.
    static let mark: CGFloat = 15
    /// The name beside the mark.
    static let name: CGFloat = 14
    /// What sits under the name: a plan, an account, a count.
    static let detail: CGFloat = 10.5
    /// The page's side gutter, and with it the width a row's hover highlight can reach. One
    /// number for the header, the content and the foot, so the title and the rows share an
    /// edge.
    static let gutter: CGFloat = 10
    /// The height of everything that shares a row above a list: the search field, the chips
    /// beside it, and a round action button. They were 30, 28 and 30, and a 2pt difference
    /// in a row of three controls reads as a mistake rather than a hierarchy.
    static let control: CGFloat = 30
}

struct PageProviderMark: View {
    @Environment(\.passyTheme) private var theme
    var provider: String
    var size: CGFloat

    /// The wire slug and the artwork are two vocabularies: a connection says `anthropic`
    /// and the bundle's mark is `claude`. Without this, the card drew the app's own bar for
    /// a provider whose logo it ships, which reads as a provider it does not know.
    private var brand: String {
        switch provider.lowercased() {
        case "anthropic", "claude-code", "claude": "claude"
        case "openai-api", "openai", "codex": "codex"
        case "google", "gemini", "googlegemini": "gemini"
        case "zai", "glm": "zhipu"
        case "moonshot": "kimi"
        case "xai": "grok"
        case "opencode-go": "opencode"
        case "antigravity": "antigravity"
        default: provider
        }
    }

    var body: some View {
        // The reference's own path first: a vector at 16pt is the mark, where a 24pt
        // NSImage resampled down to 16 is an approximation of it. Only the vendors the
        // reference has no path for fall through to the bundled file.
        if let brand = MarkBrand.brand(for: brand) {
            BrandMarkView(brand: brand, size: size)
                .foregroundStyle(PageStyle.ink(theme).opacity(0.86))
        } else if let stem = ModelLogo.stem(for: brand, provider: brand),
           let image = ModelLogo.image(for: stem, tint: NSColor(PageStyle.ink(theme)), alwaysTint: true) {
            // The ink is painted into the pixels, not applied by `.renderingMode(.template)`:
            // the modifier disagrees between a capture and a live window, and a white mark on
            // a white panel is a logo that is simply not there.
            Image(nsImage: image)
                .resizable()
                .interpolation(.high)
                .scaledToFit()
                .frame(width: size, height: size)
        } else {
            // No reference path and no bundled artwork: the row is somebody's own endpoint,
            // and the app's mark is the honest answer. A letter tile invented a brand from
            // the first character, which is how "aws-bedrock" and every provider this app
            // does not ship artwork for ended up wearing letters that mean nothing.
            PassyMarkView(size: size)
        }
    }
}

/// The designed pages' search field: a fixed width, 30 high, a 13pt magnifier inside the
/// well, and no clear button — the field is short enough to select and delete, and a second
/// glyph inside a two-word box crowds the one word it holds.
struct PageSearchField: View {
    /// The width every list's field uses. Models, Cards and Connections each carried their
    /// own number (132, 152, 152), so moving between tabs shifted the chips beside the field
    /// by twenty points and the pages looked like they belonged to different apps.
    static let listWidth: CGFloat = 152

    @Environment(\.passyTheme) private var theme
    @Binding var text: String
    var placeholder: String
    var width: CGFloat = 132

    var body: some View {
        HStack(spacing: 6) {
            PageGlyph(symbol: "magnifyingglass", size: 13, weight: .semibold)
                .foregroundStyle(PageStyle.muted(theme))

            TextField(
                "",
                text: $text,
                prompt: Text(placeholder).foregroundStyle(PageStyle.muted(theme))
            )
            .textFieldStyle(.plain)
            .font(.system(size: 11.5))
            .foregroundStyle(PageStyle.ink(theme))
        }
        .padding(.horizontal, 10)
        .frame(width: width, height: PageRowMetrics.control, alignment: .leading)
        .background(PageStyle.fill(theme), in: RoundedRectangle(cornerRadius: 10, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 10, style: .continuous)
                .strokeBorder(PageStyle.rule(theme), lineWidth: 1)
        )
    }
}

/// Which menu a capture opens.
///
/// `--select-open` opens every menu on the page, and four open menus overlap into a pile
/// that photographs nothing. `--open-chip <label>` opens the one whose chip says that, so a
/// single card's padding, width and placement can be looked at.
enum PageChipArgs {
    static func opens(_ label: String) -> Bool {
        let args = ProcessInfo.processInfo.arguments
        if let i = args.firstIndex(of: "--open-chip"), i + 1 < args.count {
            return args[i + 1].caseInsensitiveCompare(label) == .orderedSame
        }
        return args.contains("--select-open")
    }
}

/// One row of every menu in the app.
///
/// Four chips had grown four rows: 24pt and 26pt tall, 9pt and 10pt inset, the tick on the
/// left in one and the right in another. The difference is invisible one menu at a time and
/// obvious beside each other, which is exactly how a settings row ends up looking like it
/// belongs to a different app.
///
/// The tick rides the trailing edge, behind the name, so every option starts on the same
/// edge and a ticked one gains a mark rather than pushing its name out. A count sits just
/// before it, where the numbers line up.
struct PageMenuRow: View {
    @Environment(\.passyTheme) private var theme
    var title: String
    /// A trailing number, for a menu whose options are lists of things.
    var count: Int?
    /// A trailing word, for a menu whose options differ by what they do.
    var detail: String?
    var selected = false
    var showsTick = true
    var action: () -> Void

    var body: some View {
        Button(action: action) {
            HStack(spacing: 6) {
                // No slot in front of the name: an option is a word, not a column of words
                // indented past a tick that is only there for one of them.
                Text(title)
                    .font(.system(size: 11.5, weight: selected ? .semibold : .regular))
                    .lineLimit(1)
                // A word and its tick are one thing: the tick sits immediately after the
                // option it confirms, not at the card's far edge with a field of empty space
                // between. Options that carry a number or a note keep their trailing slot,
                // because there the tick belongs in the same column as the other rows.
                if showsTick, selected, detail == nil, count == nil {
                    PageGlyph(symbol: "checkmark", size: 10, weight: .bold)
                        .foregroundStyle(PageStyle.ink(theme))
                        .frame(width: 9, height: 9)
                }
                // A plain option owes nothing to its right edge, so there is no spacer to take
                // up the slack: the card ends at the tick, with the same padding on both
                // sides of the row. The trailing slot exists only for options that fill it.
                if detail != nil || count != nil {
                    Spacer(minLength: 6)
                }
                if let detail {
                    Text(detail)
                        .font(.system(size: 11))
                        .foregroundStyle(PageStyle.muted(theme))
                        .lineLimit(1)
                }
                if let count {
                    Text("\(count)")
                        .font(.system(size: 10))
                        .monospacedDigit()
                        .foregroundStyle(PageStyle.muted(theme))
                }
                // Behind the name, and drawn only when it is true: an unticked option owes
                // the menu nothing on its right edge.
                if showsTick, selected, detail != nil || count != nil {
                    PageGlyph(symbol: "checkmark", size: 10, weight: .bold)
                        .foregroundStyle(PageStyle.ink(theme))
                        .frame(width: 9, height: 9)
                }
            }
            .foregroundStyle(PageStyle.ink(theme).opacity(selected ? 1 : 0.75))
            .padding(.horizontal, 10)
            .frame(height: 24)
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
    }
}

/// A menu row that reports instead of offering.
///
/// Same measure, same padding, same height as an option, because it stands in the same list.
/// What it does not have is a press: there is nothing behind it to filter to, so the trailing
/// slot that holds an option's tick holds a warning instead, in the amber the app uses for a
/// credential that is one edit from working. The reason is the hover: the list stays a list of
/// names, and the card does not grow a second column to explain one of them.
struct PageMenuAlert: View {
    @Environment(\.passyTheme) private var theme
    var title: String
    var note: String

    var body: some View {
        HStack(spacing: 6) {
            Text(title)
                .font(.system(size: 11.5))
                .foregroundStyle(PageStyle.muted(theme))
                .lineLimit(1)
            Spacer(minLength: 6)
            // The mark alone, in the slot a tick would take. The sentence behind it is the
            // hover, not a second column of copy in a 214pt card.
            PageGlyph(symbol: "exclamationmark.triangle.fill", size: 9, weight: .semibold)
                .foregroundStyle(PageStyle.amber(theme))
        }
        .padding(.horizontal, 10)
        .frame(height: 24)
        .frame(maxWidth: .infinity, alignment: .leading)
        .help("\(title) sent no models: \(note)")
    }
}

/// The chrome of a chip: the app's one height, radius, fill and chevron.
///
/// A chip is a button, and every chip that opens a menu is the same button: what differs is
/// the word on it, whether it carries a count, and what its menu does with a press.
struct PageChipButton: View {
    @Environment(\.passyTheme) private var theme
    var title: String
    var count: Int?
    var glyph: String?
    var active = false
    var open = false
    /// Two points off each side, and a tighter pair inside, for a row that holds every
    /// filter at once. Six chips at the full measure are 14.5pt wider than the panel's
    /// content, so the row overflowed its gutter and pulled the spend card out with it.
    /// The reference trims the same way (`px-1` against `px-2`) on exactly these rows.
    var compact = false
    var action: () -> Void

    @State private var hovering = false

    var body: some View {
        Button(action: action) {
            HStack(spacing: compact ? 4 : 6) {
                if let glyph {
                    PageGlyph(symbol: glyph, size: 12, weight: .semibold)
                        .foregroundStyle(PageStyle.ink(theme).opacity(0.75))
                }
                Text(title)
                    .font(.system(size: 11.5, weight: active ? .semibold : .regular))
                    .lineLimit(1)
                if let count {
                    Text("\(count)")
                        .font(.system(size: 10))
                        .foregroundStyle(PageStyle.muted(theme))
                        .monospacedDigit()
                }
                PageGlyph(symbol: "chevron.down", size: 12, weight: .semibold)
                    .foregroundStyle(PageStyle.ink(theme).opacity(0.4))
                    .rotationEffect(open ? .degrees(180) : .zero)
            }
            .foregroundStyle(PageStyle.ink(theme).opacity(active ? 1 : 0.85))
            .padding(.horizontal, compact ? 6 : 8)
            .frame(height: PageRowMetrics.control)
            .background(
                active
                    ? PageStyle.ink(theme).opacity(0.09)
                    : (hovering || open ? PageStyle.fill(theme) : PageStyle.chip(theme)),
                in: RoundedRectangle(cornerRadius: 10, style: .continuous)
            )
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .fixedSize()
        .onHover { hovering = $0 }
    }
}

/// A filter that accepts several answers at once, drawn as the prototype's chip: quiet at
/// rest, darkened while it is doing something, and **never printing "All"** — a chip that
/// says All says neither what it filters nor what a press would do.
///
/// The menu stays open across presses because choosing "Claude and Codex" is one question
/// asked once, not two visits; the label never changes, only the count behind it.
struct PageFilterChip: View {
    @Environment(\.passyTheme) private var theme
    var label: String
    var values: Set<String>
    var options: [String]
    var compact = false
    /// Options that cannot be chosen, and the sentence that says why.
    ///
    /// A connection the catalogue could not ask is still one of the connections this page is
    /// a list of, so it stands in the menu where it would be if it answered. It is not an
    /// answer to the filter, so it takes no tick and cannot be pressed; the reason takes the
    /// trailing slot the tick would have used.
    var alerts: [String: String] = [:]
    var onChange: (Set<String>) -> Void

    @State private var open = false

    init(
        label: String,
        values: Set<String>,
        options: [String],
        compact: Bool = false,
        alerts: [String: String] = [:],
        onChange: @escaping (Set<String>) -> Void
    ) {
        self.label = label
        self.values = values
        self.options = options
        self.compact = compact
        self.alerts = alerts
        self.onChange = onChange
        _open = State(initialValue: PageChipArgs.opens(label))
    }

    private var active: Bool { !values.isEmpty }

    /// A filter with nothing to filter by still opens: the menu is where the page answers
    /// the question, and a chip that silently refuses reads as a control that is broken. What
    /// it must not do is open onto an empty card, so the card carries one line saying so.
    private var empty: Bool { options.isEmpty }

    var body: some View {
        PageChipButton(
            title: label,
            active: active,
            open: open,
            compact: compact,
            action: { open.toggle() }
        )
        .chipMenu(isOpen: $open, width: 214, snug: empty) {
            let rows = VStack(alignment: .leading, spacing: 0) {
                if empty {
                    // The page's own sentence, in the place the answer would have been. Not
                    // "nothing here": the list may be filtered, empty, or not loaded yet, and
                    // all three mean the same thing to the person reading it.
                    Text("No results")
                        .font(.system(size: 11.5))
                        .foregroundStyle(PageStyle.muted(theme))
                        .padding(.horizontal, 10)
                        .padding(.vertical, 3)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }

                ForEach(options, id: \.self) { option in
                    if let note = alerts[option] {
                        PageMenuAlert(title: option, note: note)
                    } else {
                        PageMenuRow(title: option, selected: values.contains(option)) {
                            var next = values
                            if values.contains(option) { next.remove(option) } else { next.insert(option) }
                            onChange(next)
                        }
                    }
                }
            }
            // Ten models is a list longer than the panel can hold under this row, and a card
            // that runs off the window is a clipped card. Past eight rows it scrolls.
            if options.count > 8 {
                ScrollView(.vertical) { rows }
                    .frame(height: 236)
                    .scrollIndicators(.never)
            } else {
                rows
            }
        }
    }
}

// MARK: - Fields and buttons

/// The app's one text field: radius 10, a filled well inside a 1pt hairline, 13pt text.
///
/// The ring does not change on focus. A field that grows a brighter border when you click it
/// makes the page flinch on every visit, and the caret already says where the typing goes.
/// One treatment across Settings' port, Connections' keys and a trace's URL.
struct PageTextField: View {
    @Environment(\.passyTheme) private var theme
    @Binding var text: String
    var placeholder: String
    var height: CGFloat = 36

    var body: some View {
        TextField(
            "",
            text: $text,
            prompt: Text(placeholder).foregroundStyle(PageStyle.muted(theme))
        )
        .textFieldStyle(.plain)
        .font(.system(size: 13))
        .foregroundStyle(PageStyle.ink(theme))
        .padding(.horizontal, 12)
        .frame(height: height)
        .background(PageStyle.fill(theme), in: RoundedRectangle(cornerRadius: 10, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 10, style: .continuous)
                .strokeBorder(PageStyle.rule(theme), lineWidth: 1)
        )
    }
}

/// A select drawn as a field: the value, and a chevron where a field's text ends.
///
/// A native `Picker` on macOS wears the platform's own bezel and stands a head taller than
/// every other control on the panel; a `Menu` collapses whatever label it is handed. This is
/// the same field as its neighbours, with a popover behind it — the treatment `PageModeChip`
/// already uses a row above.
struct PageSelectField: View {
    @Environment(\.passyTheme) private var theme
    var value: String
    var options: [String]
    /// A control that sits at the end of a settings row rather than owning a line: shorter,
    /// narrower, and at the row's type size. The menu is the same one either way.
    var compact = false
    var onSelect: (String) -> Void

    @State private var hovering = false
    @State private var open = false

    init(
        value: String,
        options: [String],
        compact: Bool = false,
        onSelect: @escaping (String) -> Void
    ) {
        self.value = value
        self.options = options
        self.compact = compact
        self.onSelect = onSelect
        // A capture cannot open a menu, so `--select-open` opens every one on the page: the
        // list's own placement, and whether it fits, is otherwise unphotographable.
        _open = State(
            initialValue: ProcessInfo.processInfo.arguments.contains("--select-open")
        )
    }

    /// The card's width: the widest option plus its own padding, a gap, and a tick.
    ///
    /// Measured from the strings rather than from a layout, because a menu row fills whatever
    /// width it is handed and so can never report the width it needs.
    private var menuWidth: CGFloat {
        guard compact else { return 200 }
        let font = NSFont.systemFont(ofSize: 11.5, weight: .semibold)
        let widest = options.reduce(0.0) { widest, option in
            max(widest, (option as NSString).size(withAttributes: [.font: font]).width)
        }
        // 10pt on each side, 6 between the word and its tick, 9 for the tick: the same trail
        // as the lead, and nothing behind it.
        return (widest + 35).rounded(.up)
    }

    var body: some View {
        Button { open.toggle() } label: {
            HStack(spacing: 8) {
                Text(value)
                    .font(.system(size: compact ? 11.5 : 13))
                    .foregroundStyle(PageStyle.ink(theme))
                    .lineLimit(1)
                if !compact {
                    Spacer(minLength: 0)
                }
                PageGlyph(symbol: "chevron.down", size: compact ? 10 : 12, weight: .semibold)
                    .foregroundStyle(PageStyle.ink(theme).opacity(0.4))
            }
            .padding(.horizontal, compact ? 9 : 12)
            .frame(maxWidth: compact ? nil : .infinity)
            .frame(height: compact ? 26 : 36)
            .background(
                hovering ? PageStyle.fillStrong(theme) : PageStyle.fill(theme),
                in: RoundedRectangle(cornerRadius: 10, style: .continuous)
            )
            .overlay(
                RoundedRectangle(cornerRadius: 10, style: .continuous)
                    .strokeBorder(PageStyle.rule(theme), lineWidth: 1)
            )
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        // A select at the end of a row hangs its list from its right edge, and its card is as
        // wide as its widest word plus the tick that confirms it: 200pt for "30 days" left a
        // column of empty space behind every option.
        .chipMenu(isOpen: $open, width: menuWidth, edge: .trailing) {
            VStack(alignment: .leading, spacing: 0) {
                ForEach(options, id: \.self) { option in
                    PageMenuRow(title: option, selected: option == value) {
                        onSelect(option)
                        open = false
                    }
                }
            }
        }
    }
}

struct PageQuietButton: View {
    @Environment(\.passyTheme) private var theme
    var title: String
    var mark: String?
    var glyph: String?
    var height: CGFloat = 26
    var enabled = true
    var action: () -> Void

    @State private var hovering = false

    var body: some View {
        Button {
            guard enabled else { return }
            action()
        } label: {
            HStack(spacing: 4) {
                if let mark {
                    ConnectionsMark(kind: .brand(ModelLogo.stem(for: mark, provider: mark) ?? mark), size: 12)
                        .opacity(enabled ? 1 : 0.45)
                }
                if let glyph {
                    PageGlyph(symbol: glyph, size: 12, weight: .bold)
                }
                Text(title)
                    .font(.system(size: 11, weight: .medium))
            }
            .foregroundStyle(enabled ? PageStyle.ink(theme) : PageStyle.muted(theme))
            .frame(height: height)
            .padding(.horizontal, 10)
            .background(
                enabled && hovering ? PageStyle.fillStrong(theme) : PageStyle.fill(theme),
                in: RoundedRectangle(cornerRadius: 6)
            )
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .allowsHitTesting(enabled)
    }
}

/// The filled primary, for the one commit on a panel: `Add endpoint`, `Add provider`, `Save`.
struct PagePrimaryButton: View {
    @Environment(\.passyTheme) private var theme
    var title: String
    var height: CGFloat = 26
    var enabled = true
    var action: () -> Void

    @State private var hovering = false

    var body: some View {
        Button {
            guard enabled else { return }
            action()
        } label: {
            Text(title)
                .font(.system(size: 11.5, weight: .semibold))
                .foregroundStyle(PageStyle.onInk(theme))
                .frame(height: height)
                .padding(.horizontal, 12)
                .background(
                    PageStyle.ink(theme).opacity(hovering && enabled ? 0.85 : 1),
                    in: RoundedRectangle(cornerRadius: 6)
                )
                .opacity(enabled ? 1 : 0.3)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .allowsHitTesting(enabled)
    }
}

/// Text only until hovered: Cancel, Delete.
struct PageGhostButton: View {
    @Environment(\.passyTheme) private var theme
    var title: String
    var height: CGFloat = 26
    var action: () -> Void

    @State private var hovering = false

    var body: some View {
        Button(action: action) {
            Text(title)
                .font(.system(size: 11, weight: .medium))
                .foregroundStyle(hovering ? PageStyle.ink(theme) : PageStyle.muted(theme))
                .frame(height: height)
                .padding(.horizontal, 10)
                .background(
                    hovering ? PageStyle.fill(theme) : .clear,
                    in: RoundedRectangle(cornerRadius: 6)
                )
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
    }
}

/// A 20pt glyph button beside a line of text: edit, disconnect.
struct PageMiniButton: View {
    @Environment(\.passyTheme) private var theme
    var symbol: String
    var help: String
    var action: () -> Void

    @State private var hovering = false

    var body: some View {
        Button(action: action) {
            PageGlyph(symbol: symbol, size: symbol == "checkmark" ? 11 : 12, weight: .semibold)
                .foregroundStyle(hovering ? PageStyle.ink(theme) : PageStyle.muted(theme))
                .frame(width: 20, height: 20)
                .background(
                    hovering ? PageStyle.fillStrong(theme) : .clear,
                    in: RoundedRectangle(cornerRadius: 5, style: .continuous)
                )
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .help(help)
    }
}

/// A chip that names a mode rather than a filter: it always shows a value, never "All", and
/// carries a count per option, because the count is what a person is scanning for.
struct PageModeChip: View {
    @Environment(\.passyTheme) private var theme
    var title: String
    var counts: [String: Int]
    var options: [String]
    /// A glyph before the title, for a mode chip whose job needs saying with a mark rather
    /// than a word — the pie that says "this changes how the ring is cut".
    var glyph: String?
    /// The trimmed measure, for a row that holds every filter at once. See `PageChipButton`.
    var compact = false
    var onChange: (String) -> Void

    @State private var open = false

    init(
        title: String,
        counts: [String: Int],
        options: [String],
        glyph: String? = nil,
        compact: Bool = false,
        onChange: @escaping (String) -> Void
    ) {
        self.title = title
        self.counts = counts
        self.options = options
        self.glyph = glyph
        self.compact = compact
        self.onChange = onChange
        _open = State(initialValue: PageChipArgs.opens(title))
    }

    var body: some View {
        PageChipButton(
            title: title,
            count: counts[title],
            glyph: glyph,
            open: open,
            compact: compact,
            action: { open.toggle() }
        )
        .chipMenu(isOpen: $open, width: 214) {
            VStack(alignment: .leading, spacing: 0) {
                ForEach(options, id: \.self) { option in
                    PageMenuRow(
                        title: option,
                        count: counts[option],
                        selected: option == title,
                        // No tick: the bold name already says which list is open, and a tick
                        // this far right pushed the count column off the words beside it.
                        showsTick: false
                    ) {
                        onChange(option)
                        open = false
                    }
                }
            }
        }
    }
}

// MARK: - Scrolling

/// Brings a row into view when it appears.
///
/// The header's plus opens a row rather than a sheet, and Custom is the last row: on a list
/// taller than the panel, opening it below the fold looks like nothing happened. The scroller
/// belongs to the shell, so a page cannot ask it to scroll — but a probe inside the row can,
/// once it is in the hierarchy.
struct ScrollsIntoView: NSViewRepresentable {
    var margin: CGFloat = 12

    func makeNSView(context: Context) -> NSView { ScrollProbe(margin: margin) }
    func updateNSView(_ nsView: NSView, context: Context) {}
}

private final class ScrollProbe: NSView {
    private let margin: CGFloat

    init(margin: CGFloat) {
        self.margin = margin
        super.init(frame: .zero)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("not used") }

    override func viewDidMoveToSuperview() {
        super.viewDidMoveToSuperview()
        // Two passes. The probe is placed before SwiftUI has settled the row's height, and a
        // row that opens a panel grows *after* the fact — scrolling only on arrival landed
        // where the row used to be, which is why an opened row's form stayed below the fold.
        DispatchQueue.main.async { [weak self] in self?.reveal() }
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.16) { [weak self] in self?.reveal() }
    }

    /// Put the row's top at the top of the viewport, rather than nudging it the least
    /// distance that makes it *partly* visible: a row that opens a form needs the room under
    /// it, not its last line.
    private func reveal() {
        guard let scrollView = enclosingScrollView,
              let document = scrollView.documentView
        else { return }
        let rect = convert(bounds, to: document)
        let clip = scrollView.contentView
        let limit = max(0, document.frame.height - clip.bounds.height)
        let target = min(max(0, rect.minY - margin), limit)
        // Already there: an animation that goes nowhere still costs a frame, and the second
        // pass usually finds the first one had settled it.
        guard abs(clip.bounds.origin.y - target) > 0.5 else { return }
        NSAnimationContext.runAnimationGroup { context in
            context.duration = 0.18
            context.timingFunction = CAMediaTimingFunction(name: .easeOut)
            clip.animator().setBoundsOrigin(NSPoint(x: clip.bounds.origin.x, y: target))
        } completionHandler: { [weak scrollView] in
            if let scrollView { scrollView.reflectScrolledClipView(scrollView.contentView) }
        }
    }
}
