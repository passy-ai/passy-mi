import ServiceManagement

/// Whether the app opens when this Mac's user logs in.
///
/// `SMAppService.mainApp` is the supported way to do this on macOS 13 and later: the system
/// owns the item, so it appears in Login Items with the app's own name and can be switched
/// off there as well, which a `LaunchAgent` written by hand could not. It is also the only
/// one that survives an app update.
enum LoginItem {
    /// Whether this bundle lives somewhere a login item can keep pointing at across a
    /// reboot. A copy under a project's build directory is deleted and recreated by the next
    /// build, so registering it makes an item that works until the next build and then does
    /// not, which reads as a switch that never did anything.
    static var isInstalled: Bool {
        let path = Bundle.main.bundlePath
        return path.hasPrefix("/Applications/") || path.hasPrefix(NSHomeDirectory() + "/Applications/")
    }

    /// The state the system reports, which is the truth even when it was changed in System
    /// Settings rather than here.
    static var isOn: Bool { SMAppService.mainApp.status == .enabled }

    /// `requiresApproval` is its own state: the item is registered but the person has to
    /// allow it in Login Items, and a switch that showed "on" through that would be lying.
    static var requiresApproval: Bool { SMAppService.mainApp.status == .requiresApproval }

    /// Turns the login item on or off, answering the system's refusal rather than assuming
    /// it worked: registration fails for an app that is not in a place the system will
    /// launch from, and a silent failure reads as a broken switch.
    static func set(_ on: Bool) -> String? {
        do {
            if on {
                try SMAppService.mainApp.register()
            } else {
                try SMAppService.mainApp.unregister()
            }
            return nil
        } catch {
            return error.localizedDescription
        }
    }
}
