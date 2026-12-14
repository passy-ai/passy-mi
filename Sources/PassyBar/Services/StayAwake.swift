import AppKit
import Foundation
import Security

/// `AuthorizationExecuteWithPrivileges` is deprecated in favour of a blessed helper, and
/// Swift refuses to name deprecated-before-10.9 symbols at all. The call itself still exists
/// and still asks SecurityAgent, which is the whole point: it is the only prompt an app can
/// raise that offers Touch ID. A blessed helper would be the modern answer, and it is a
/// second login item for one boolean.
@_silgen_name("AuthorizationExecuteWithPrivileges")
private func executeWithPrivileges(
    _ auth: AuthorizationRef,
    _ path: UnsafePointer<CChar>,
    _ flags: AuthorizationFlags,
    _ arguments: UnsafeMutablePointer<UnsafePointer<CChar>?>,
    _ communicationsPipe: UnsafeMutablePointer<UnsafeMutablePointer<FILE>?>?
) -> OSStatus

/// Keeps this Mac awake while the panel says so.
///
/// Two facts, and they are not the same fact:
///
/// 1. **Idle sleep** is a user-space decision, so `caffeinate` holds it off without asking
///    anybody for a password. That covers a long agent run with the lid open.
/// 2. **Lid-close sleep** is `pmset -a disablesleep`, which is a root setting. It asks for
///    the password once per change, through the system's own authorisation sheet, and it is
///    written back to 0 the moment the switch goes off or the app quits. Nobody should end up
///    with a Mac that never sleeps again because a menubar app crashed with a switch on.
@MainActor
final class StayAwake: ObservableObject {
    static let shared = StayAwake()

    /// `caffeinate` is running: idle, disk and system sleep are held off. No password.
    @Published private(set) var active = false
    /// The lid's setting is off too, which is the one half macOS keeps behind a password.
    @Published private(set) var lidClosed = false
    /// When the current stretch started.
    @Published private(set) var since: Date?
    /// How long the stretch has been running, in whole seconds, republished every second.
    ///
    /// The count used to be computed from `since` on demand and nothing republished it: the
    /// button drew "Stop 00:00:00" once, at the moment the switch was pressed, and stayed
    /// there. The switch looked frozen, and a switch that looks frozen reads as one that did
    /// not work, whatever the machine was actually doing.
    @Published private(set) var elapsedSeconds = 0
    private var ticker: Timer?
    /// What the person was told when a privileged step did not happen.
    @Published private(set) var problem: String?

    private var caffeinate: Process?
    /// Set when *this app* turned lid-close sleep off, so quitting only undoes our own change.
    private var disablesSleepWritten = false

    var elapsed: String {
        Self.clock(elapsedSeconds)
    }

    /// `01:02:09`: hours are not capped, because a run can outlast a day.
    static func clock(_ seconds: Int) -> String {
        String(format: "%02d:%02d:%02d", seconds / 3600, (seconds % 3600) / 60, seconds % 60)
    }

    /// Reads the clock from `since` rather than adding a second per tick, so a tick that was
    /// missed while the Mac was asleep does not lose time.
    private func tick() {
        guard let since else { return }
        elapsedSeconds = max(0, Int(Date().timeIntervalSince(since)))
    }

    func toggle(_ on: Bool) {
        on ? start() : stop()
    }

    /// The main switch: `caffeinate` only. It needs no password because it changes nothing
    /// the machine keeps after this process exits.
    func start() {
        guard !active else { return }
        problem = nil

        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/caffeinate")
        // -d display, -i idle, -m disk, -s system, -u user active: the same set the shell
        // function used, because a Mac that sleeps during a test run is the failure this is
        // for.
        process.arguments = ["-dimsu"]
        do {
            try process.run()
            caffeinate = process
        } catch {
            problem = "caffeinate did not start: \(error.localizedDescription)"
            return
        }

        active = true
        // Cover the lid too when the approval is already in place.
        //
        // `caffeinate` holds off idle and system sleep, and macOS still sleeps on a closed lid
        // unless `disablesleep` is set: the switch that covers that lived under this one, so
        // the feature read as "does not work" until somebody found it. Once the approval has
        // been granted the write costs nothing and asks nothing, so holding the whole machine
        // awake is what this switch now means. Without the approval nothing is asked here
        // either: the row says what the lid needs, and the sub-option is how you grant it.
        if hasRule && !lidClosed {
            if runPmset(1) {
                lidClosed = true
                disablesSleepWritten = true
                rememberLidOwner()
            }
        }
        since = Date()
        elapsedSeconds = 0
        ticker?.invalidate()
        ticker = Timer.scheduledTimer(withTimeInterval: 0.5, repeats: true) { [weak self] _ in
            self?.tick()
        }
        // Added to the common modes so the count keeps running while a menu is tracking, which
        // is the one moment a person is looking at it.
        if let ticker {
            RunLoop.main.add(ticker, forMode: .common)
        }
    }

    /// The sub-option: hold off lid-close sleep as well. Root, so it asks, and refusing is an
    /// answer rather than a failure -- the Mac still stays awake with the lid open.
    func setLidClosed(_ on: Bool) {
        guard on != lidClosed else { return }
        problem = nil
        if on {
            // First press ever: write the scoped rule, so this is the last prompt about it.
            if !hasRule { installRule() }
            guard runPmset(1) else {
                lidClosed = false
                if problem == nil { problem = "The lid setting needs your password." }
                return
            }
            lidClosed = true
            disablesSleepWritten = true
            rememberLidOwner()
        } else {
            _ = runPmset(0)
            lidClosed = false
            disablesSleepWritten = false
            forgetLidOwner()
        }
    }

    func stop() {
        ticker?.invalidate()
        ticker = nil
        elapsedSeconds = 0
        caffeinate?.terminate()
        caffeinate = nil
        if disablesSleepWritten { setLidClosed(false) }
        active = false
        since = nil
        problem = nil
    }

    /// One privileged `pmset` write.
    ///
    /// Through Security.framework rather than `osascript ... with administrator privileges`.
    /// The scripted sheet is presented by a helper the app cannot describe, so it offers a
    /// password field and nothing else. `AuthorizationCopyRights` asks the same SecurityAgent
    /// from inside this process, which is what lets macOS offer Touch ID first on a Mac that
    /// has it, with the password as the fallback underneath.
    /// One privileged `pmset` write.
    ///
    /// Through Security.framework rather than `osascript ... with administrator privileges`.
    /// The scripted sheet is drawn by a helper the app cannot describe, so it offers a password
    /// field and nothing else. `AuthorizationCopyRights` asks the same SecurityAgent from
    /// inside this process, which is what makes macOS offer Touch ID first on a Mac that has it.
    /// The one-time setup that removes the prompt for good, without a signed helper.
    ///
    /// A Developer ID costs money and `SMAppService` will not register an ad-hoc helper, so
    /// the privileged helper this app would prefer cannot exist here. What can exist is a
    /// scoped rule: this exact command, for the admin group, no password. It is written once
    /// through the system sheet and then the switch is instant.
    ///
    /// The trade is real and worth stating where the code is: every process running as this
    /// user could flip lid-close sleep without being asked. It is one boolean, not a shell,
    /// which is the only reason this is defensible at all.
    static let rulePath = "/etc/sudoers.d/passy-pmset"

    /// The process that owns the lid setting.
    ///
    /// `disablesleep` outlives the app that wrote it: a crash, a force quit or a debugger
    /// leaves the Mac unable to sleep, and the only thing that would have undone it was the
    /// quit handler. The pid is kept beside the setting, and a launch that finds its owner
    /// gone puts the machine back the way it was.
    static var markerURL: URL {
        GatewayController.configDir.appendingPathComponent("awake.pid")
    }

    /// Whether the one-time approval has been written.
    ///
    /// Existence, not readability. The file is `root:wheel 0440`, so the one test that matters
    /// here — "can this process read it" — is false for every administrator, and it was the test
    /// this used. The rule was in place, `sudo -n` accepted it, and the switch still asked for a
    /// password every time and still promised it would ask only once.
    var hasRule: Bool { FileManager.default.fileExists(atPath: Self.rulePath) }

    @discardableResult
    func installRule() -> Bool {
        problem = nil
        let body = """
        %admin ALL=(root) NOPASSWD: /usr/bin/pmset -a disablesleep 1, /usr/bin/pmset -a disablesleep 0
        """
        let escaped = body.replacingOccurrences(of: "\n", with: "\\n")
        let script = """
        do shell script "printf '%s\\n' '\(escaped)' > \(Self.rulePath) && chmod 0440 \(Self.rulePath) && chown root:wheel \(Self.rulePath)" with administrator privileges
        """
        guard let apple = NSAppleScript(source: script) else { return false }
        var error: NSDictionary?
        apple.executeAndReturnError(&error)
        if let error {
            if (error[NSAppleScript.errorNumber] as? Int) != -128 {
                problem = error[NSAppleScript.errorMessage] as? String
            }
            return false
        }
        return hasRule
    }

    /// Undoes a lid setting this app wrote and then died before clearing.
    ///
    /// Called once at launch. A marker whose pid is still running belongs to the app that is
    /// running (this one), and is left alone.
    func reconcile() {
        let url = Self.markerURL
        guard let raw = try? String(contentsOf: url, encoding: .utf8),
              let pid = pid_t(raw.trimmingCharacters(in: .whitespacesAndNewlines)) else { return }
        if pid == getpid() || processIsAlive(pid) { return }
        // The owner is gone. With the approval in place this costs nothing; without it the
        // machine can only be left as it is, because nothing here may ask for a password at
        // launch.
        if runPmset(0) {
            try? FileManager.default.removeItem(at: url)
        }
    }

    private func processIsAlive(_ pid: pid_t) -> Bool {
        guard pid > 0 else { return false }
        if kill(pid, 0) == 0 { return true }
        return errno == EPERM
    }

    private func rememberLidOwner() {
        try? Data("\(getpid())\n".utf8).write(to: Self.markerURL)
    }

    private func forgetLidOwner() {
        try? FileManager.default.removeItem(at: Self.markerURL)
    }

    private func runPmset(_ value: Int) -> Bool {
        // With the rule in place there is nothing to approve, so the switch never raises a
        // sheet again. Without it, the sheet is the only way and Touch ID is whatever macOS
        // offers an ad-hoc build, which on this Mac is a password field.
        if hasRule {
            let process = Process()
            process.executableURL = URL(fileURLWithPath: "/usr/bin/sudo")
            process.arguments = ["-n", "/usr/bin/pmset", "-a", "disablesleep", "\(value)"]
            do {
                try process.run()
                process.waitUntilExit()
                // A rule on disk that sudo will not honour is the same as no rule: fall through
                // to the sheet rather than refusing a change the person asked for.
                if process.terminationStatus == 0 { return true }
            } catch {
                problem = "pmset did not run: \(error.localizedDescription)"
                return false
            }
        }
        return runPmsetWithSheet(value)
    }

    private func runPmsetWithSheet(_ value: Int) -> Bool {
        var auth: AuthorizationRef?
        let flags: AuthorizationFlags = [.interactionAllowed, .extendRights, .preAuthorize]
        guard AuthorizationCreate(nil, nil, flags, &auth) == errAuthorizationSuccess, let auth else {
            problem = "macOS would not open its approval sheet."
            return false
        }
        defer { AuthorizationFree(auth, [.destroyRights]) }

        var execute = AuthorizationItem(name: kAuthorizationRightExecute, valueLength: 0, value: nil, flags: 0)
        var rights = AuthorizationRights(count: 1, items: &execute)
        guard AuthorizationCopyRights(auth, &rights, nil, flags, nil) == errAuthorizationSuccess else {
            // Cancel is an answer, not a failure: idle sleep is still held off, and the row
            // says which half is missing.
            if problem == nil { problem = "Lid-close sleep needs approval. Idle sleep is still held off." }
            return false
        }

        var argv: [UnsafePointer<CChar>?] = []
        for string in ["-a", "disablesleep", "\(value)"] {
            let copy = string.withCString { strdup($0) }
            argv.append(copy.map { UnsafePointer($0) })
        }
        defer {
            for pointer in argv {
                if let pointer { free(UnsafeMutablePointer(mutating: pointer)) }
            }
        }
        argv.append(nil)

        var status: OSStatus = errAuthorizationDenied
        argv.withUnsafeMutableBufferPointer { buffer in
            status = executeWithPrivileges(
                auth,
                "/usr/bin/pmset",
                [],
                UnsafeMutablePointer(mutating: buffer.baseAddress!),
                nil
            )
        }
        if status != errAuthorizationSuccess {
            problem = "pmset did not run (\(status))."
            return false
        }
        return true
    }
}
