import AppKit
import CryptoKit
import Foundation
import Observation
import Security

/// The local passy bar gateway, owned by this app.
///
/// It used to be a second menu bar item: a Go tray app that was both the status item and
/// the localhost proxy, with its settings behind AppleScript dialogs. Two icons for one
/// product is the whole problem — the panel is where you look, so the panel is where the
/// gateway has to live. The Go binary still does the proxying (there is no reason to
/// reimplement SSE passthrough and OTLP in Swift), but it runs headless, as a child of
/// this process, with no status item of its own.
///
/// This type is therefore the gateway's whole control surface: process supervision, the
/// settings document, and the Keychain writes for provider secrets. It deliberately
/// mirrors the Go app's on-disk formats exactly — same file, same field names, same
/// Keychain service and account — because the CLI and `--print-config` still exist and a
/// second format would mean two truths about which provider is live.
@MainActor
@Observable
final class GatewayController {
    /// The one controller the app runs. The card form lives several views away from it and
    /// receives its data as values, so this is how the page writes a card back rather than
    /// threading a closure through four views for one Save.
    static weak var shared: GatewayController?

    init() {
        GatewayController.shared = self
    }

    enum Status: Equatable {
        case stopped
        case starting
        case running(port: Int)
        case failed(String)

        var isRunning: Bool {
            if case .running = self { return true }
            return false
        }
    }

    // MARK: - Observable state

    private(set) var status: Status = .stopped
    private(set) var settings = GatewaySettings.defaults
    /// The last failure from a control action (a bad cap, a Keychain refusal). Separate
    /// from `status`: a rotate that failed must not read as a gateway that is down.
    private(set) var error: String?
    /// Port of a gateway that was already listening before this app started.
    private(set) var isExternal = false

    // MARK: - Private state

    private var process: Process?
    private var stdout = Pipe()
    private var buffered = Data()
    private var stoppingDeliberately = false
    private var adoptedPort: Int?
    /// Consecutive unattended relaunches. Reset as soon as one comes back up, so a helper
    /// that dies once a week keeps being restarted and a helper that cannot start at all
    /// stops after a handful of tries instead of spinning.
    private var relaunchAttempts = 0

    private static let healthGrace: UInt64 = 6_000_000_000

    // MARK: - Paths

    /// `PASSYBAR_CONFIG_DIR` relocates the whole document, exactly as it does for the Go
    /// binary. It exists so a test can run a second gateway without touching the real
    /// settings — and this side has to honour it or the two would disagree about where
    /// the file is.
    static var configDir: URL {
        if let override = ProcessInfo.processInfo.environment["PASSYBAR_CONFIG_DIR"],
           !override.isEmpty {
            return URL(fileURLWithPath: override, isDirectory: true)
        }
        let base = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
            ?? URL(fileURLWithPath: NSHomeDirectory())
        return base.appendingPathComponent("passybar", isDirectory: true)
    }

    static var settingsURL: URL {
        configDir.appendingPathComponent("settings.json")
    }

    /// The helper ships inside the bundle, and it is the only one this app will run.
    ///
    /// It used to fall back to a second checkout's binary when the bundle had none, which
    /// made a developer build quietly depend on a path outside this repository: two builds of
    /// the same gateway, and no way to tell from the panel which one was answering.
    static var helperURL: URL? {
        Bundle.main.url(forResource: "passybar", withExtension: nil, subdirectory: "gateway")
    }

    // MARK: - Lifecycle

    /// Starts the gateway if nothing is serving, and adopts a gateway that is already up.
    ///
    /// Adoption matters on a developer machine where the Go app still runs: two processes
    /// binding loopback ports and writing one settings file would race, so seeing a live
    /// gateway means reading its port and leaving it alone.
    func start() async {
        guard process == nil, !status.isRunning else { return }
        reloadSettings()
        if let live = await Self.probeRunningGateway() {
            adoptedPort = live
            isExternal = true
            status = .running(port: live)
            return
        }
        if settings.port > 0, await Self.isOurGateway(port: settings.port) {
            let port = settings.port
            adoptedPort = port
            isExternal = true
            status = .running(port: port)
            return
        }
        await launch()
    }

    func stop() {
        stopProcess(deliberate: true)
        status = .stopped
        isExternal = false
        adoptedPort = nil
    }

    func restart() async {
        stopProcess(deliberate: true)
        status = .stopped
        await launch()
    }

    /// Called from `applicationWillTerminate`: a gateway left behind would keep a port
    /// bound and a settings file open with nobody able to see it.
    func shutdown() {
        stopProcess(deliberate: true)
    }

    private func launch() async {
        guard let helper = Self.helperURL else {
            status = .failed("The gateway helper is not in this build.")
            return
        }
        // The Go side creates the file on first run with a generated key; writing one
        // here first would produce an empty key that the proxy rejects.
        let pipe = Pipe()
        let task = Process()
        task.executableURL = helper
        task.arguments = ["--headless"]
        var environment = ProcessInfo.processInfo.environment
        if let override = environment["PASSYBAR_CONFIG_DIR"], !override.isEmpty {
            environment["PASSYBAR_CONFIG_DIR"] = override
        }
        task.environment = environment
        task.standardOutput = pipe
        task.standardError = pipe

        stdout = pipe
        buffered.removeAll()
        stoppingDeliberately = false
        status = .starting

        pipe.fileHandleForReading.readabilityHandler = { [weak self] handle in
            let data = handle.availableData
            guard !data.isEmpty else { return }
            Task { @MainActor [weak self] in self?.ingest(data) }
        }

        do {
            try task.run()
        } catch {
            status = .failed(error.localizedDescription)
            return
        }
        process = task

        // The panel can be open for days and every agent on the machine points at this
        // port. A helper that disappears (a crash, a `killall`, a wake from sleep that
        // lost it) used to leave the panel saying "not running" until someone thought to
        // restart the app, and the agent's next request failing with no explanation.
        // Supervising it is the difference between a gateway and a process that started.
        task.terminationHandler = { [weak self] exited in
            Task { @MainActor [weak self] in self?.helperExited(exited) }
        }

        // A gateway that dies on launch (a port taken, a bad settings file) has to say so
        // rather than sit in "starting" forever.
        let deadline = Date().addingTimeInterval(Double(Self.healthGrace) / 1_000_000_000)
        while Date() < deadline {
            try? await Task.sleep(nanoseconds: 120_000_000)
            if !status.isRunning, process?.isRunning != true {
                status = .failed(lastLogLine ?? "The gateway exited.")
                return
            }
            if status.isRunning { return }
        }
        if !status.isRunning {
            status = .failed(lastLogLine ?? "The gateway did not report a port.")
        }
    }

    /// Put the helper back when it leaves without being asked.
    private func helperExited(_ exited: Process) {
        guard !stoppingDeliberately, process === exited else { return }
        process = nil
        status = .failed(lastLogLine ?? "The gateway exited.")
        guard relaunchAttempts < 8 else { return }
        relaunchAttempts += 1
        let delay = min(Double(relaunchAttempts) * 1.5, 12)
        Task { @MainActor [weak self] in
            try? await Task.sleep(nanoseconds: UInt64(delay * 1_000_000_000))
            guard let self, !self.stoppingDeliberately, self.process == nil,
                  !self.status.isRunning else { return }
            await self.launch()
            if self.status.isRunning { self.relaunchAttempts = 0 }
        }
    }

    private func stopProcess(deliberate: Bool) {
        stoppingDeliberately = deliberate
        if deliberate { relaunchAttempts = 0 }
        stdout.fileHandleForReading.readabilityHandler = nil
        process?.terminationHandler = nil
        process?.terminate()
        process = nil
    }

    // MARK: - Output

    private var lastLogLine: String?

    private func ingest(_ data: Data) {
        buffered.append(data)
        while let newline = buffered.firstIndex(of: 0x0A) {
            let lineData = buffered[buffered.startIndex..<newline]
            buffered.removeSubrange(buffered.startIndex...newline)
            let line = String(decoding: lineData, as: UTF8.self)
            receive(line)
        }
    }

    /// The Go binary prints `key=value` lines for exactly this purpose:
    ///
    ///     listening=127.0.0.1:61808
    ///     base_url=http://127.0.0.1:61808/v1
    ///     gateway_key=…
    ///
    /// Parsing `listening=` rather than reading `port` from settings matters: the port is
    /// assigned by the kernel, so the file is only correct after the fact.
    private func receive(_ line: String) {
        let trimmed = line.trimmingCharacters(in: .whitespaces)
        if !trimmed.isEmpty { lastLogLine = trimmed }

        if let range = trimmed.range(of: "listening=") {
            let address = trimmed[range.upperBound...].split(separator: " ").first.map(String.init) ?? ""
            if let port = Int(address.split(separator: ":").last ?? ""), port > 0 {
                status = .running(port: port)
                reloadSettings()
            }
            return
        }
        if trimmed.hasPrefix("base_url="),
           let port = URL(string: String(trimmed.dropFirst("base_url=".count)))?.port,
           port > 0, !status.isRunning {
            status = .running(port: port)
            reloadSettings()
        }
    }

    // MARK: - Settings document

    /// The document as it is on disk right now, or nil when there is none to read.
    static func readSettings() -> GatewaySettings? {
        guard let data = try? Data(contentsOf: settingsURL),
              let decoded = try? JSONDecoder().decode(GatewaySettings.self, from: data) else {
            return nil
        }
        return decoded
    }

    func reloadSettings() {
        guard let decoded = Self.readSettings() else { return }
        settings = decoded
    }

    /// Every path in the file that decoding and re-encoding would lose.
    ///
    /// The panel edits this document, so a field it cannot model is a field it deletes.
    /// Empty means a save through the app keeps everything the gateway wrote, which is the
    /// property the whole subscription feature rests on: a plan saved through this side has
    /// to keep its login and its account, or the next boot reads it as a key that lost its
    /// secret. Reported rather than asserted so the check can run on a real file.
    static func droppedPaths() -> [String] {
        guard let data = try? Data(contentsOf: settingsURL),
              let original = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let decoded = readSettings(),
              let reencoded = try? JSONEncoder().encode(decoded),
              let ours = try? JSONSerialization.jsonObject(with: reencoded) as? [String: Any]
        else { return ["settings.json could not be read"] }
        var missing: [String] = []
        walk(original, ours, path: "", into: &missing)
        return missing
    }

    private static func walk(_ theirs: Any, _ ours: Any, path: String, into missing: inout [String]) {
        if let theirDict = theirs as? [String: Any] {
            guard let ourDict = ours as? [String: Any] else {
                missing.append(path.isEmpty ? "/" : path)
                return
            }
            for (key, value) in theirDict {
                // A null and a missing key mean the same thing in this document: nothing.
                // The Go side writes `"limits": null` for an empty list and reads both.
                if value is NSNull { continue }
                let child = path.isEmpty ? key : path + "." + key
                guard let mine = ourDict[key] else {
                    missing.append(child)
                    continue
                }
                walk(value, mine, path: child, into: &missing)
            }
            return
        }
        if let theirArray = theirs as? [Any], let ourArray = ours as? [Any] {
            for (index, value) in theirArray.enumerated() where index < ourArray.count {
                walk(value, ourArray[index], path: path + "[\(index)]", into: &missing)
            }
        }
    }

    /// Writes the document, then restarts the child: the Go binary loads settings once at
    /// boot, so a change that is not followed by a restart is a change that is not live.
    private func mutate(_ change: (inout GatewaySettings) -> Void) async throws {
        // Change the document that is on disk, not the copy that was read at boot.
        //
        // The gateway writes this file too — every connection made in the panel lands there
        // first — and it is the authority on what exists. Applying a panel change to a stale
        // copy wrote the file without the connections made since the copy was taken, so a
        // provider added a minute earlier disappeared the next time an unrelated setting was
        // saved. Reading first makes the write an edit instead of a replacement.
        var next = Self.readSettings() ?? settings
        change(&next)
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.prettyPrinted, .sortedKeys]
        let encoded = try encoder.encode(next)
        let data = Self.keepingUnknown(encoded)

        let dir = Self.configDir
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true,
                                                attributes: [.posixPermissions: 0o700])
        // The document as it was, beside the document as it is: a write that loses anything
        // is then a file to copy back rather than something to reconstruct from memory.
        if let before = try? Data(contentsOf: Self.settingsURL), !before.isEmpty {
            try? before.write(to: Self.settingsURL.appendingPathExtension("bak"))
        }
        try data.write(to: Self.settingsURL, options: [.atomic])
        try FileManager.default.setAttributes([.posixPermissions: 0o600],
                                             ofItemAtPath: Self.settingsURL.path)
        settings = next
        if status.isRunning, !isExternal { await restart() }
    }

    /// Carries across any top-level key this app's model does not know about. The gateway
    /// and newer builds write fields this decoder was never told about, and saving one
    /// setting used to silently delete them: cards, limits, a collector added by a build
    /// ahead of this one. Keeping them is cheaper than teaching the model every field twice.
    private static func keepingUnknown(_ data: Data) -> Data {
        guard let onDisk = try? Data(contentsOf: settingsURL),
              let before = try? JSONSerialization.jsonObject(with: onDisk) as? [String: Any],
              var after = try? JSONSerialization.jsonObject(with: data) as? [String: Any]
        else { return data }

        var merged = false
        for (key, value) in before {
            if after[key] == nil {
                after[key] = value
                merged = true
                continue
            }
            // One level down too: `tracing` gained a list of collectors, and a model that
            // knew only the first three fields wrote the section back without them.
            if let old = value as? [String: Any],
               let current = after[key] as? [String: Any] {
                var grown = current
                var touched = false
                for (inner, innerValue) in old where grown[inner] == nil {
                    grown[inner] = innerValue
                    touched = true
                }
                if touched {
                    after[key] = grown
                    merged = true
                }
            }
        }
        guard merged, JSONSerialization.isValidJSONObject(after),
              let out = try? JSONSerialization.data(
                withJSONObject: after, options: [.prettyPrinted, .sortedKeys]
              )
        else { return data }
        return out
    }

    // MARK: - Actions

    /// The host an agent is given, decided once rather than spelled out at each call site.
    ///
    /// `localhost` is what a person types, copies and pastes, and the gateway binds `[::1]`
    /// as well as `127.0.0.1` so the name works. The dotted quad stays as the fallback for the
    /// one case where the name is a lie: another server already holds `::1` on this port.
    /// Addressing the gateway by IP everywhere, to guard against a collision that has not
    /// happened, made the ordinary case unshareable.
    static var host: String { "localhost" }
    static var fallbackHost: String { "127.0.0.1" }

    /// The URL an agent pastes. `ipFallback` asks for the dotted quad, for the caller that
    /// has found `::1` taken on this port and has to say something that still resolves.
    func endpointURL(ipFallback: Bool = false) -> String? {
        guard let port else { return nil }
        let host = ipFallback ? Self.fallbackHost : Self.host
        return "http://\(host):\(port)/v1"
    }

    var baseURL: String {
        switch status {
        case .running: return endpointURL() ?? "not running"
        case .starting: return "starting…"
        case .stopped: return "not running"
        case .failed: return "not running"
        }
    }

    var port: Int? {
        if case .running(let port) = status { return port }
        return nil
    }

    func copyBaseURL(ipFallback: Bool = false) {
        guard let url = endpointURL(ipFallback: ipFallback) else { return }
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(url, forType: .string)
    }

    func copyCardToken(_ card: GatewaySettings.Card) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(card.token, forType: .string)
    }

    /// Mints a card and puts its key on the clipboard.
    ///
    /// The token is shown once, here, because that is the moment it is meant to be used:
    /// you create the card to hand its key to an agent. It stays readable in the document
    /// afterwards (the file is 0600), which is what lets you copy it again next week without
    /// minting a second card — the panel's job is to keep agents connected, not to make key
    /// recovery a ceremony.

    /// Puts a card in the gateway's document, so the token it hands you is one the gateway
    /// will accept.
    ///
    /// The token is minted by the caller, in the panel's own format, because the two things
    /// that must agree about it are the panel and the agent, not the gateway: the gateway only
    /// has to hold the string. A card that lives in the panel's memory and never lands here is
    /// a key nothing routes, which is the difference between showing a card and minting one.
    /// The gateway's own HTTP client, when one is serving. Used for a change the running
    /// process has to see: it holds the document in memory, so a write to the file behind its
    /// back is a card the panel shows and the gateway refuses.
    private var liveAPI: PassyClient? {
        guard status.isRunning, let port, !settings.gatewayKey.isEmpty,
              let base = URL(string: "http://127.0.0.1:\(port)")
        else { return nil }
        return PassyClient(baseURL: base, apiKey: settings.gatewayKey)
    }

    /// The vendor slugs a flow collects, turned into the connection ids a card stores.
    ///
    /// A card is scoped to *connections*, not vendors: two Claude seats are two ids, and a
    /// card naming the slug would match neither. Unmatched slugs are dropped rather than
    /// passed through, because an id the gateway does not know is an entry that scopes the
    /// card to nothing. With no gateway to ask, the slugs are returned as they came: a card
    /// written to the document before the process is up is read back against ids at next
    /// launch, and inventing ids would be worse than storing what we were given.
    private func resolveProviderIDs(_ slugs: [String]) async -> [String] {
        guard let api = liveAPI, let rows = try? await api.providers() else {
            return slugs
        }
        // `provider` is the vendor slug and `id` is the connection: one slug can own several
        // rows (two Claude seats), so every match is kept. `kind` is deliberately not matched
        // -- it is the billing shape ("byok", "subscription"), and comparing it to a vendor
        // name would scope a card to whichever connections happened to share a billing word.
        var ids: [String] = []
        for slug in slugs {
            let wanted = slug.lowercased()
            for row in rows where row.provider.lowercased() == wanted {
                if !ids.contains(row.id) { ids.append(row.id) }
            }
        }
        return ids
    }

    @discardableResult
    func addCard(
        name: String,
        token: String,
        providerIDs: [String]? = nil,
        providerSlugs: [String]? = nil
    ) async -> GatewaySettings.Card? {
        // A card stores connection *ids*, while the flow that describes one collects vendor
        // *slugs* ("anthropic", "openai"): the flow never sees the gateway's opaque ids,
        // because it is naming what you connected rather than which credential row. Writing
        // the slugs straight through produced a card whose every provider was unmatched, so
        // its key authenticated and then reached nothing. Resolved here, once, so no call site
        // has to know which of the two it is holding.
        var ids = providerIDs ?? []
        if let slugs = providerSlugs, !slugs.isEmpty {
            ids = await resolveProviderIDs(slugs)
        }
        // A running gateway mints the card itself, so the token it hands back is the one the
        // page draws and the one the proxy accepts. Writing the file instead would leave an
        // adopted gateway holding the document it read at boot, and every request on the new
        // key would come back "missing or invalid card key".
        if let api = liveAPI {
            do {
                let created = try await api.createKey(
                    name: name, usageLimit: nil, providers: ids
                )
                error = nil
                // The gateway wrote the card under the token it minted. The copy this app
                // holds is from before that write, so it still has the panel's draft token
                // and the old list: reading it back is what makes the page's key the one the
                // gateway accepts, the moment the card appears.
                reloadSettings()
                return GatewaySettings.Card(
                    id: created.id,
                    name: created.name,
                    token: created.token,
                    providers: ids.isEmpty ? nil : ids,
                    createdAt: ISO8601DateFormatter().string(from: Date())
                )
            } catch {
                // Fall through to the document: a gateway that answered badly is still better
                // served by a card it reads at next launch than by no card at all.
                self.error = nil
            }
        }
        let card = GatewaySettings.Card(
            id: "c\(Int(Date().timeIntervalSince1970 * 1000))",
            name: name,
            token: token,
            providers: ids.isEmpty ? nil : ids,
            createdAt: ISO8601DateFormatter().string(from: Date())
        )
        do {
            try await mutate { document in
                var cards = document.cards ?? []
                cards.append(card)
                document.cards = cards
            }
            error = nil
            return card
        } catch {
            self.error = error.localizedDescription
            return nil
        }
    }

    func removeCard(_ card: GatewaySettings.Card) async {
        // Disabling is removing: the gateway has one state for a card, and a card it keeps
        // is a key that still routes.
        if let api = liveAPI {
            _ = try? await api.setKey(card.id, active: false)
        }
        do {
            try await mutate { $0.cards?.removeAll { $0.id == card.id } }
            error = nil
        } catch {
            self.error = error.localizedDescription
        }
    }

    /// Retires a card, or puts it back, through the gateway so the state is in the document.
    ///
    /// Archive used to be a set in the page's memory: the card left the shelf, the file never
    /// changed, and the next launch listed it as if nothing had happened.
    func setCardArchived(_ id: String, archived: Bool) async {
        if let api = liveAPI {
            _ = try? await api.setCardArchived(id, archived: archived)
        } else {
            // No gateway running: the document is still the truth for the next boot.
            do {
                try await mutate { document in
                    guard let index = document.cards?.firstIndex(where: { $0.id == id }) else { return }
                    document.cards?[index].archived = archived
                }
            } catch {
                self.error = error.localizedDescription
                return
            }
        }
        reloadSettings()
    }

    /// Writes a whole card: its name, the providers it accepts and the endpoints it forwards
    /// to. This is what the card's Save means, and until it existed the form edited a copy in
    /// memory -- the card looked saved, the document never changed, and the next load put the
    /// old list back. `setCardProviders` stays for the card's own provider toggles.
    func saveCard(_ card: CardRecord) async {
        do {
            try await mutate { document in
                var cards = document.cards ?? []
                // The id is the card. The name is only a label: matching on it let two cards
                // that happened to share a name overwrite each other, and let a save land on
                // the wrong one the moment a card was renamed. The key is the second half of
                // the identity, for a record saved before the id was known, so a name alone
                // can never pick a record.
                if let index = cards.firstIndex(where: {
                    $0.id == card.id || ($0.name == card.name && $0.token == card.key)
                }) {
                    cards[index].name = card.name
                    cards[index].providers = card.providers.isEmpty ? nil : card.providers
                    cards[index].sinks = card.traces.isEmpty ? nil : card.traces
                } else {
                    cards.append(
                        GatewaySettings.Card(
                            id: card.id,
                            name: card.name,
                            token: card.key,
                            providers: card.providers.isEmpty ? nil : card.providers,
                            sinks: card.traces.isEmpty ? nil : card.traces,
                            createdAt: nil
                        )
                    )
                }
                document.cards = cards
            }
            error = nil
        } catch {
            self.error = error.localizedDescription
        }
    }

    func setCardProviders(_ card: GatewaySettings.Card, providerIDs: [String]) async {
        // The live route is the only one that changes a card's scope: there is no PATCH for a
        // card, so a scoped card is written as a new one and the old token retired.
        if let api = liveAPI, let created = try? await api.createKey(
            name: card.name, usageLimit: nil, providers: providerIDs
        ) {
            _ = try? await api.setKey(card.id, active: false)
            do {
                try await mutate { document in
                    document.cards?.removeAll { $0.id == card.id }
                    var cards = document.cards ?? []
                    cards.append(
                        GatewaySettings.Card(
                            id: created.id, name: created.name, token: created.token,
                            providers: providerIDs.isEmpty ? nil : providerIDs,
                            createdAt: ISO8601DateFormatter().string(from: Date())
                        )
                    )
                    document.cards = cards
                }
                error = nil
                return
            } catch {
                self.error = error.localizedDescription
                return
            }
        }
        do {
            try await mutate { document in
                guard let index = document.cards?.firstIndex(where: { $0.id == card.id }) else { return }
                document.cards?[index].providers = providerIDs.isEmpty ? nil : providerIDs
            }
            error = nil
        } catch {
            self.error = error.localizedDescription
        }
    }

    /// Moving the port is a restart: the Go side reads its settings once at boot.
    /// Takes the configured port again, for the case where it was busy when the change was
    /// made: the document already holds the number, so this is a restart rather than a write.
    func retryPort() async {
        guard status.isRunning, !isExternal else { return }
        await restart()
    }

    func setPort(_ port: Int) async {
        guard port != settings.port else { return }
        do {
            try await mutate { $0.port = port }
            error = nil
        } catch {
            self.error = error.localizedDescription
        }
    }

    /// Wipes the install back to a first run: no connections, no cards, no keys, no
    /// ledger, no collected traces. "Reset data" used to empty three lists in the document
    /// and leave the credentials, the history and the caches behind, which is not a reset
    /// anyone can test a first run with.
    ///
    /// The gateway is stopped first, because it holds the document and the ledger open, and
    /// started again afterwards so it writes a fresh document with a fresh key.
    func resetData() async {
        stop()
        let dir = Self.configDir
        let fm = FileManager.default

        // Secrets older builds kept in the Keychain are removed with the rest: a leftover
        // item is exactly what the one-time migration would bring back as a connection.
        for provider in settings.providers ?? [] {
            try? GatewayKeychain.delete(account: provider.keyID ?? provider.id)
        }

        for name in [
            "settings.json", "usage.jsonl", "traces.jsonl",
            "usage-cache.json", "models-cache.json", "logs",
        ] {
            try? fm.removeItem(at: dir.appendingPathComponent(name))
        }
        try? fm.removeItem(at: dir.appendingPathComponent("credentials"))
        UserDefaults.standard.removeObject(forKey: "passy.models.off")

        settings = GatewaySettings.defaults
        NotificationCenter.default.post(name: .passyDidReset, object: nil)

        await start()
        // The fresh document appears when the gateway boots, not when it is asked to. Reading
        // it too early left the panel holding a document with no key in it, which is exactly
        // the state a reset exists to avoid.
        for _ in 0..<40 where !FileManager.default.fileExists(atPath: Self.settingsURL.path) {
            try? await Task.sleep(nanoseconds: 100_000_000)
        }
        reloadSettings()
        error = nil
    }

    func setServeModels(_ on: Bool) async {
        guard on != settings.servesModels else { return }
        do {
            try await mutate { $0.serveModels = on }
            error = nil
        } catch {
            self.error = error.localizedDescription
        }
    }

    func setTracing(
        enabled: Bool? = nil,
        bodies: Bool? = nil,
        endpoint: String? = nil,
        retentionDays: Int? = nil
    ) async {
        do {
            try await mutate { document in
                if var tracing = document.tracing {
                    if let enabled { tracing.enabled = enabled }
                    if let bodies { tracing.bodies = bodies }
                    if let endpoint, !endpoint.isEmpty {
                        tracing.endpoint = endpoint
                    }
                    if let retentionDays {
                        tracing.retentionDays = retentionDays
                    }
                    document.tracing = tracing
                } else {
                    document.tracing = GatewaySettings.Tracing(
                        enabled: enabled ?? true,
                        endpoint: endpoint ?? GatewaySettings.defaultTraceEndpoint,
                        project: GatewaySettings.defaultTraceProject,
                        bodies: bodies ?? false
                    )
                }
            }
            error = nil
        } catch {
            self.error = error.localizedDescription
        }
    }

    /// Turns forwarding on or off for every collector at once.
    ///
    /// The switch used to write a UserDefaults flag and nothing else: the document said
    /// "forward" and no collector had ever been told, so the row was a local opinion about
    /// a setting the exporter never read. Now the switch moves the same `enabled` flag the
    /// Traces shelf writes, which is what decides whether a span leaves this machine.
    func setForwarding(_ on: Bool) async {
        do {
            try await mutate { document in
                guard var tracing = document.tracing else { return }
                tracing.forward = on
                if var sinks = tracing.sinks, !sinks.isEmpty {
                    for index in sinks.indices {
                        sinks[index].enabled = on
                    }
                    tracing.sinks = sinks
                }
                // Collecting is what makes forwarding possible at all: a person turning
                // forwarding on has asked for traces to exist.
                if on { tracing.enabled = true }
                document.tracing = tracing
            }
            error = nil
        } catch {
            self.error = error.localizedDescription
        }
    }

    /// Stores the secret in the Keychain under the provider's own id, which is how the Go
    /// side looks it up: `settings.json` carries only the id and a fingerprint, and never
    /// the key itself.
    func addProvider(kind: String, baseURL: String, name: String, secret: String) async {
        let trimmedSecret = secret.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmedSecret.isEmpty else {
            error = "That key is empty."
            return
        }
        guard let url = URL(string: baseURL), url.scheme != nil else {
            error = "That base URL is not a URL."
            return
        }
        let id = Self.randomID()
        do {
            try GatewayKeychain.set(account: id, secret: trimmedSecret)
        } catch {
            self.error = error.localizedDescription
            return
        }
        let provider = GatewaySettings.Provider(
            id: id,
            name: name.isEmpty ? kind : name,
            kind: kind,
            baseURL: baseURL.hasSuffix("/") ? String(baseURL.dropLast()) : baseURL,
            keyID: id,
            fingerprint: Self.fingerprint(trimmedSecret)
        )
        do {
            try await mutate { document in
                var list = document.providers ?? []
                list.append(provider)
                document.providers = list
                document.activeProvider = id
            }
            error = nil
        } catch {
            try? GatewayKeychain.delete(account: id)
            self.error = error.localizedDescription
        }
    }

    /// Moves provider secrets an older build left in the Keychain into the gateway's own
    /// key store, once.
    ///
    /// Keys used to be Keychain items. The gateway reads files now (a headless child of an
    /// ad-hoc signed app cannot answer a Keychain prompt), so a connection added before
    /// that change still lists itself and fails every call with "the key is not readable".
    /// This is the repair: every connection whose secret file is missing is checked in the
    /// Keychain, handed to the gateway, and the item is removed once it took.
    @MainActor
    func migrateLegacySecrets() async {
        guard let port = port else { return }
        let key = settings.gatewayKey
        guard !key.isEmpty else { return }
        let config = Self.configDir
        let api = PassyClient(baseURL: URL(string: "http://127.0.0.1:\(port)")!, apiKey: key)
        for provider in settings.providers ?? [] {
            // A subscription's credential is a login bundle, not a pasted key.
            guard provider.kind != "subscription" else { continue }
            let account = provider.keyID.isEmpty ? provider.id : provider.keyID
            let file = config.appendingPathComponent("credentials/keys/\(account)")
            if FileManager.default.fileExists(atPath: file.path) { continue }
            guard let secret = GatewayKeychain.get(account: account) else { continue }
            do {
                try await api.restoreProviderKey(id: provider.id, token: secret)
                try? GatewayKeychain.delete(account: account)
            } catch {
                // Leave the item in place: the next launch tries again, and a key in two
                // places is better than a connection with none.
            }
        }
    }

    func removeProvider(_ provider: GatewaySettings.Provider) async {
        do {
            try await mutate { document in
                document.providers?.removeAll { $0.id == provider.id }
                document.limits?.removeAll { $0.keyID == provider.keyID }
                if document.activeProvider == provider.id {
                    document.activeProvider = document.providers?.last?.id ?? ""
                }
            }
            try? GatewayKeychain.delete(account: provider.keyID)
            error = nil
        } catch {
            self.error = error.localizedDescription
        }
    }

    func activateProvider(_ provider: GatewaySettings.Provider) async {
        do {
            try await mutate { $0.activeProvider = provider.id }
            error = nil
        } catch {
            self.error = error.localizedDescription
        }
    }

    func setLimit(keyID: String, windowSeconds: Int64, capTokens: Int64) async {
        guard capTokens > 0 else {
            error = "A token cap has to be a positive number."
            return
        }
        let limit = GatewaySettings.Limit(
            id: Self.randomID(),
            keyID: keyID,
            windowSeconds: windowSeconds,
            capTokens: capTokens,
            setAt: ISO8601DateFormatter().string(from: Date())
        )
        do {
            try await mutate { document in
                var list = document.limits ?? []
                // One cap per window per key: setting it again replaces it rather than
                // stacking a second, which would make the ledger refuse at whichever
                // came first with no way to see why.
                list.removeAll { $0.keyID == keyID && $0.windowSeconds == windowSeconds }
                list.append(limit)
                document.limits = list
            }
            error = nil
        } catch {
            self.error = error.localizedDescription
        }
    }

    func removeLimit(_ limit: GatewaySettings.Limit) async {
        do {
            try await mutate { $0.limits?.removeAll { $0.id == limit.id } }
            error = nil
        } catch {
            self.error = error.localizedDescription
        }
    }

    func openSettingsFile() {
        reloadSettings()
        if FileManager.default.fileExists(atPath: Self.settingsURL.path) {
            NSWorkspace.shared.activateFileViewerSelecting([Self.settingsURL])
        } else {
            NSWorkspace.shared.open(Self.configDir)
        }
    }

    // MARK: - Helpers

    /// 32 hex characters, the same shape the Go side's `NewID` produces, so a provider id
    /// written here reads like every other id in the document.
    static func randomID() -> String {
        var bytes = [UInt8](repeating: 0, count: 16)
        _ = SecRandomCopyBytes(kSecRandomDefault, bytes.count, &bytes)
        return bytes.map { String(format: "%02x", $0) }.joined()
    }

    /// First 8 bytes of the secret's SHA-256, hex — the Go side's `keys.Fingerprint`.
    /// Enough to notice "the same key twice" without keeping anything derived from it.
    static func fingerprint(_ secret: String) -> String {
        let digest = SHA256.hash(data: Data(secret.trimmingCharacters(in: .whitespaces).utf8))
        return digest.prefix(8).map { String(format: "%02x", $0) }.joined()
    }

    /// Whether a passy bar gateway answers on this port — ours, not merely *something*.
    ///
    /// Any local server can answer `/health` with a 200, and port 3201 is exactly where
    /// another product in this stack likes to listen. Adopting it on a status code alone
    /// would make the panel claim it is serving a port that somebody else owns, so the
    /// health body has to name this service.
    private static func isOurGateway(port: Int) async -> Bool {
        guard let url = URL(string: "http://127.0.0.1:\(port)/health") else { return false }
        var request = URLRequest(url: url)
        request.timeoutInterval = 0.6
        guard let (data, response) = try? await URLSession.shared.data(for: request),
              let code = (response as? HTTPURLResponse)?.statusCode, code < 400,
              let body = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let service = body["service"] as? String else { return false }
        return service == "passy-bar-gateway"
    }

    /// Looks for a gateway another process already started, by asking the ports a
    /// passy bar gateway could plausibly be on. Settings is the first place to look; the
    /// scan is the fallback for a gateway whose port was never written back.
    private static func probeRunningGateway() async -> Int? {
        guard let data = try? Data(contentsOf: settingsURL),
              let decoded = try? JSONDecoder().decode(GatewaySettings.self, from: data) else {
            return nil
        }
        let candidates = decoded.port > 0 ? [decoded.port] : []
        for port in candidates where await isOurGateway(port: port) { return port }
        return nil
    }
}

/// The provider secrets, in the login Keychain, under the service the Go binary reads.
enum GatewayKeychain {
    private static let service = "passybar"

    enum Failure: LocalizedError {
        case status(OSStatus)
        var errorDescription: String? {
            switch self {
            case .status(let code):
                return "Keychain refused the key (OSStatus \(code))."
            }
        }
    }

    static func set(account: String, secret: String) throws {
        let base: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
        let data = Data(secret.utf8)
        let update: [String: Any] = [kSecValueData as String: data]
        let status = SecItemUpdate(base as CFDictionary, update as CFDictionary)
        switch status {
        case errSecSuccess:
            return
        case errSecItemNotFound:
            var add = base
            add[kSecValueData as String] = data
            add[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlock
            let added = SecItemAdd(add as CFDictionary, nil)
            guard added == errSecSuccess else { throw Failure.status(added) }
        default:
            throw Failure.status(status)
        }
    }

    /// Reads a secret back, for the one-time move out of the Keychain. Nil covers every
    /// reason it cannot: missing, refused, or waiting on a prompt nobody will answer.
    static func get(account: String) -> String? {
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecReturnData as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne,
        ]
        var item: CFTypeRef?
        guard SecItemCopyMatching(query as CFDictionary, &item) == errSecSuccess,
              let data = item as? Data,
              let secret = String(data: data, encoding: .utf8) else { return nil }
        return secret
    }

    static func delete(account: String) throws {
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
        let status = SecItemDelete(query as CFDictionary)
        guard status == errSecSuccess || status == errSecItemNotFound else {
            throw Failure.status(status)
        }
    }
}

// MARK: - The document

/// `~/.config/passybar/settings.json`, mirrored field for field.
///
/// Kept separate from `Credentials` (this app's own config) on purpose: that file is this
/// panel's, this one belongs to the gateway and is still read by `passybar --print-config`
/// and the CLI. Coding keys are written out rather than derived, because
/// `.convertToSnakeCase` mangles `keyID` and a wrong field name here silently stops the
/// gateway from seeing a provider.
struct GatewaySettings: Codable, Equatable {
    static let defaultTraceEndpoint = "https://otlp.abslm.nl/v1/traces"
    static let defaultTraceProject = "passy-bar-gateway"

    /// One upstream connection, field for field with `settings.Provider` in the gateway.
    ///
    /// This is a document the gateway writes, and the panel writes it back. A field missing
    /// here is a field the panel deletes: the file is loaded into this struct, changed, and
    /// encoded whole, so anything the Go side knows and this side does not is gone after the
    /// first save. That is not a layout bug, it is a data-loss bug — a subscription saved
    /// through this side came back without its login, so the next boot read a plan as a key
    /// that had lost its secret and every sign-in row said "needs its key".
    struct Provider: Codable, Equatable, Identifiable {
        var id: String
        var name: String
        var kind: String
        var baseURL: String
        var keyID: String
        var fingerprint: String
        /// The last four characters of the key. Not a secret: it is how a person tells two
        /// connections of the same vendor apart in a list.
        var tail: String?
        /// The handle this connection's models are addressed by (`claude/…`). Written down
        /// rather than derived from the name, so renaming a connection does not move the
        /// address its agents already use.
        var nick: String?
        /// "" or "key" for a pasted key, "oauth" for a subscription login.
        var auth: String?
        /// Whose plan an OAuth connection spends, for display only.
        var account: String?
        /// Which CLI the credential came from, so a refresh knows where to go.
        var login: String?
        var expires: String?
        /// The plan behind a subscription credential ("pro", "max"). The document keeps only
        /// the account, so this is the only place the tier is: without it the panel printed a
        /// catalogue guess ("Claude Max") for whatever plan the person actually bought.
        var plan: String?
        /// Takes the connection out of routing without deleting it.
        var disabled: Bool?
        /// The gateway's refresh of this login was refused: the credential file is still
        /// there, the plan behind it is not usable until somebody signs in again.
        var needsLogin: Bool?

        enum CodingKeys: String, CodingKey {
            case id, name, fingerprint, tail, nick, auth, account, login, expires, disabled, plan
            case needsLogin = "needs_login"
            case kind = "provider"
            case baseURL = "base_url"
            case keyID = "key_id"
        }
    }

    /// A virtual key: the credential an agent presents, backed by one or more provider
    /// keys. The token is stored in the document because it is the one secret this app has
    /// to show again later — you copy it into an agent days after creating it.
    struct Card: Codable, Equatable, Identifiable {
        var id: String
        var name: String
        var token: String
        var providers: [String]?
        /// The sinks this card's spans go to. Empty means every enabled sink.
        var sinks: [String]?
        /// Retired: kept, listed on its own shelf, and no longer a credential. Stored in the
        /// document because the archive has to survive a restart, which is the whole point.
        var archived: Bool?
        var createdAt: String?

        enum CodingKeys: String, CodingKey {
            case id, name, token, providers, sinks, archived
            case createdAt = "created_at"
        }

        /// "me_…a1b2" — enough to tell two cards apart in a list, not enough to use.
        var maskedToken: String {
            token.count > 12 ? "\(token.prefix(3))…\(token.suffix(4))" : token
        }
    }

    struct Limit: Codable, Equatable, Identifiable {
        var id: String
        var keyID: String
        var windowSeconds: Int64
        var capTokens: Int64
        var setAt: String

        enum CodingKeys: String, CodingKey {
            case id, models
            case keyID = "key_id"
            case windowSeconds = "window_seconds"
            case capTokens = "cap_tokens"
            case setAt = "set_at"
        }

        var models: [String]?

        init(id: String, keyID: String, windowSeconds: Int64, capTokens: Int64, setAt: String) {
            self.id = id
            self.keyID = keyID
            self.windowSeconds = windowSeconds
            self.capTokens = capTokens
            self.setAt = setAt
        }
    }

    /// One trace collector. The document keeps both spellings: this list, and the single
    /// endpoint on `Tracing` describing its first entry.
    struct Sink: Codable, Equatable, Identifiable {
        var id: String
        var name: String
        var endpoint: String
        var project: String
        var bodies: Bool?
        var enabled: Bool
        var cards: [String]?
    }

    struct Tracing: Codable, Equatable {
        var enabled: Bool
        var endpoint: String
        var project: String
        var bodies: Bool
        /// How long the local span log keeps a trace. Nil or zero keeps all of it.
        var retentionDays: Int?
        /// Where the spans actually go. The three fields above are the single-target
        /// spelling every earlier document uses; dropping this list on a write would delete
        /// every collector but the first.
        var sinks: [Sink]?
        /// The forwarding switch. Absent means on, which is how a fresh install ships.
        var forward: Bool?

        enum CodingKeys: String, CodingKey {
            case enabled, endpoint, project, bodies, sinks, forward
            case retentionDays = "retention_days"
        }

        init(enabled: Bool, endpoint: String, project: String, bodies: Bool,
             retentionDays: Int? = nil, sinks: [Sink]? = nil, forward: Bool? = nil) {
            self.enabled = enabled
            self.endpoint = endpoint
            self.project = project
            self.bodies = bodies
            self.retentionDays = retentionDays
            self.sinks = sinks
            self.forward = forward
        }

        init(from decoder: Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            // On when the document does not say. A file written before this key existed has no
            // opinion, and the product's answer for a fresh setup is that traces are collected
            // here; reading an absent key as "off" made every older install look like it had
            // been switched off on purpose.
            enabled = try container.decodeIfPresent(Bool.self, forKey: .enabled) ?? true
            endpoint = try container.decodeIfPresent(String.self, forKey: .endpoint) ?? ""
            project = try container.decodeIfPresent(String.self, forKey: .project) ?? ""
            bodies = try container.decodeIfPresent(Bool.self, forKey: .bodies) ?? false
            retentionDays = try container.decodeIfPresent(Int.self, forKey: .retentionDays)
            sinks = try container.decodeIfPresent([Sink].self, forKey: .sinks)
            // On when absent: the switch ships on, and it is the switch that decides whether
            // spans leave this Mac, not whether a collector happens to be listed.
            forward = try container.decodeIfPresent(Bool.self, forKey: .forward) ?? true
        }
    }

    var gatewayKey: String
    var port: Int
    var activeProvider: String
    /// Whether /v1/models answers without a card. Agents ask what they can call before
    /// they are handed a key; the catalogue is not a secret. Optional because a settings
    /// file written before this existed has no answer in it — and a required field would
    /// make the panel fail to read that file at all.
    var serveModels: Bool?
    var providers: [Provider]?
    var cards: [Card]?
    var limits: [Limit]?
    var tracing: Tracing?

    enum CodingKeys: String, CodingKey {
        case port, providers, cards, limits, tracing
        case serveModels = "serve_models"
        case gatewayKey = "gateway_key"
        case activeProvider = "active_provider"
    }

    static let defaults = GatewaySettings(
        gatewayKey: "",
        port: 3201,
        activeProvider: "",
        serveModels: true,
        providers: [],
        cards: [],
        limits: [],
        // On, unaddressed: a fresh install collects traces on this machine, which is what the
        // first page promises and what makes the Traces page show anything at all. Nothing is
        // forwarded until the person names a collector, so "on" costs them no third-party
        // traffic — the old default of off made the Traces page empty on a new install and
        // read as a broken product rather than as an untouched switch.
        tracing: Tracing(
            enabled: true,
            endpoint: "",
            project: "",
            bodies: false,
            forward: true
        )
    )

    /// On unless the document says otherwise: an agent asking for the model list is not
    /// spending anything, and refusing it is the surprising behaviour.
    var servesModels: Bool { serveModels ?? true }

    /// Cards that may use this provider, by name — the panel shows "any" when none.
    func cardProviderNames(_ card: Card, in providers: [Provider]) -> String {
        let named = (card.providers ?? []).compactMap { id in
            providers.first { $0.id == id }?.name
        }
        return named.isEmpty ? "any provider" : named.joined(separator: ", ")
    }
}
