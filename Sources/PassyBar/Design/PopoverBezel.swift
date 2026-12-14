import AppKit

/// The popover's bezel — its rounded corners *and* the little arrow — is drawn by
/// AppKit as an `NSGlassEffectView`, not by this app.
///
/// That is why the arrow showed the wallpaper while the body sat on the panel's own
/// scrim: the glass samples whatever is behind the window, and on a coloured desktop
/// the arrow read as a coloured bump on a near-black panel. macOS 26 exposes
/// `NSGlassEffectView.tintColor`, so the bezel can be tinted toward the theme instead
/// of being replaced: the silhouette, the shadow and the corner geometry stay AppKit's,
/// and only its colour becomes the app's.
///
/// The tint is deliberately strong. A weak one leaves the wallpaper visible through the
/// arrow — which is the whole complaint — and the body in front of the glass carries its
/// own scrim, so a firm tint here reads as the panel's edge rather than as a second
/// surface.
enum PopoverBezel {

    /// The tint for one appearance.
    ///
    /// Dark and light are tinted to *their own surface colour*, not to a fixed near-black
    /// or plain white: the arrow touches the top of the panel, so a tint darker than the
    /// panel shows up as a dark bump sitting on it — the silhouette of the arrow instead of
    /// the shape of the panel. `#24252B` is the dark surface's top stop; light is the white
    /// its scrim settles to.
    ///
    /// `glass` has no tint at all. It is the one theme whose whole point is the material:
    /// AppKit's own frosted glass, with the desktop moving behind it. Tinting it near-black
    /// — which is what this did — turned "glass" into a second dark mode, and the arrow
    /// into a black cap over a see-through body.
    static func tint(for theme: Passy.Theme) -> NSColor? {
        switch theme {
        // Fully opaque and exactly the panel's top stop, so the bezel's own 1 pt edge
        // disappears into the surface instead of outlining it.
        case .light:
            return NSColor(srgbRed: 1, green: 1, blue: 1, alpha: 1)
        case .dark:
            return NSColor(srgbRed: 0.141, green: 0.145, blue: 0.169, alpha: 1)
        case .glass:
            return nil
        }
    }

    /// Applies the theme's tint to every glass view in the popover's window.
    ///
    /// Called on every show and on every theme change: the window is created lazily by
    /// AppKit the first time the popover opens, so there is no earlier moment at which
    /// the view exists, and a stale tint is the one failure that would be invisible
    /// until someone switched theme and saw the old colour.
    static func apply(theme: Passy.Theme, in window: NSWindow?) {
        guard let root = window?.contentView?.superview ?? window?.contentView else { return }
        let tint = tint(for: theme)
        walk(root) { view in
            guard String(describing: type(of: view)).contains("Glass") else { return }
            // `tintColor` is a real property on `NSGlassEffectView`; setting it through
            // KVC keeps this working on a macOS that does not have the class at all,
            // where the alternative is a crash on launch to fix a colour.
            guard view.responds(to: Selector(("setTintColor:"))) else { return }
            // nil clears it, which is how glass asks for the untinted material back.
            view.setValue(tint, forKey: "tintColor")
        }

        // The bezel is also the window's *material*, and AppKit builds it as
        // `.appearanceBased` (raw 0) — the legacy, flat grey vibrancy. That is where the
        // grey came from, not from any fill of ours: with no wash at all the panel still
        // photographed as a grey slab. Glass re-points it at the popover material, which
        // is the one that keeps the wallpaper's colour behind the frost.
        guard theme == .glass else { return }
        walk(root) { view in
            guard let effect = view as? NSVisualEffectView else { return }
            effect.material = .popover
            effect.blendingMode = .behindWindow
            // `.active`, not `.followsWindowActiveState`. A popover that follows the key
            // window goes flat the moment the app is not frontmost — and a menubar panel is
            // opened *by* leaving another app, so it spent much of its life in the weak,
            // pale material: white ink over a bright wallpaper at about 2:1. Pinned, the
            // material does the darkening and the panel needs no scrim of its own.
            effect.state = .active
            effect.isEmphasized = true
        }
    }

    private static func walk(_ view: NSView, _ body: (NSView) -> Void) {
        body(view)
        for sub in view.subviews { walk(sub, body) }
    }
}
