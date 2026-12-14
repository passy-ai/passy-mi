import SwiftUI

/// The panel's one search field.
///
/// Two searches used to be built twice, each with its own idea of how a field looks: a bare
/// magnifier over text, no edge, a clear button bolted on. This is the shape both wanted —
/// a quiet rounded well, the glass inside it, and nothing else competing for the eye.
///
/// The well is `chip`, not `card`: a search field is a control, and the panel reserves the
/// card surface for content. It has an edge where the old field had none, because a field
/// with no boundary reads as a label until you click it.
struct SearchField: View {
    @Environment(\.passyTheme) private var theme
    @Binding var text: String
    var prompt: String
    /// Focus is owned by the caller when it needs to direct it (opening a tab, Esc).
    var focus: FocusState<Bool>.Binding?

    var body: some View {
        HStack(spacing: 6) {
            Image(systemName: "magnifyingglass")
                .font(.system(size: 10, weight: .medium))
                .foregroundStyle(Passy.ink(theme, text.isEmpty ? 0.34 : 0.55))

            field
                .textFieldStyle(.plain)
                .font(Passy.mono(11))
                .foregroundStyle(Passy.ink(theme))
                .onExitCommand { text = "" }

            if !text.isEmpty {
                Button {
                    text = ""
                } label: {
                    Image(systemName: "xmark.circle.fill")
                        .font(.system(size: 9.5))
                        .foregroundStyle(Passy.ink(theme, 0.38))
                }
                .buttonStyle(.plain)
                .help("Clear search")
            }
        }
        .padding(.horizontal, 8)
        .frame(height: 24)
        .background {
            RoundedRectangle(cornerRadius: 7, style: .continuous)
                .fill(Passy.chip(theme))
        }
        .overlay {
            RoundedRectangle(cornerRadius: 7, style: .continuous)
                .strokeBorder(Passy.ink(theme, 0.08), lineWidth: 0.5)
        }
        .contentShape(Rectangle())
    }

    /// The prompt carries its own colour: at the field's text colour a placeholder reads as
    /// a query that has already been typed.
    @ViewBuilder
    private var field: some View {
        let promptText = Text(prompt).foregroundStyle(Passy.ink(theme, 0.36))
        if let focus {
            TextField("", text: $text, prompt: promptText)
                .focused(focus)
        } else {
            TextField("", text: $text, prompt: promptText)
        }
    }
}
