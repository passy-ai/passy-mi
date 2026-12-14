import SwiftUI

/// Carries the current appearance down the view tree.
///
/// An `EnvironmentKey` rather than a parameter because nearly every leaf needs it: a
/// single `Text` in the deepest row has to know whether its ink is white or black. Threading
/// that through every initialiser would put a theme argument on 40 call sites that do not
/// otherwise care, and the one that forgot would render light text on a light panel.
private struct PassyThemeKey: EnvironmentKey {
    static let defaultValue: Passy.Theme = .dark
}

extension EnvironmentValues {
    var passyTheme: Passy.Theme {
        get { self[PassyThemeKey.self] }
        set { self[PassyThemeKey.self] = newValue }
    }
}

extension View {
    /// Shorthand for the two things every themed colour needs: the current theme and
    /// the ink/scrim accessor that reads it.
    func passyTheme(_ theme: Passy.Theme) -> some View {
        environment(\.passyTheme, theme)
    }
}
