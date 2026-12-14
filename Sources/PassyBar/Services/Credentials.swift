import Foundation

/// Where the API URL and key live.
///
/// Two sources, in priority order:
///
/// 1. **Environment** (`PASSY_API_KEY` / `PASSY_GATEWAY_URL`) — lets the app be
///    pointed somewhere else for testing or snapshot rendering without touching
///    any saved state.
/// 2. **`~/.config/passy-bar/config.json`** — written by the Setup tab, `0600`.
///
/// Deliberately *not* the Keychain: this app is ad-hoc signed, so every rebuild
/// changes its code identity and macOS re-prompts for access. A menubar popover
/// that asks for permission on launch is worse than one that reads a `0600` file,
/// and the file is what the `passyme` CLI already does for the same reason.
enum Credentials {

    struct Resolved {
        var baseURL: URL
        var apiKey: String
        var source: Source

        enum Source: String {
            case environment = "environment"
            case config = "config file"
            /// The panel is reading the gateway this app launched, not a saved address.
            case gateway = "from the panel's own gateway"
        }
    }

    private static var configDirectory: URL {
        URL(fileURLWithPath: ("~/.config/passy-bar" as NSString).expandingTildeInPath)
    }

    private static var configFile: URL {
        configDirectory.appendingPathComponent("config.json")
    }

    // MARK: Resolution

    static func resolve() -> Resolved? {
        if let fromEnv = resolveFromEnvironment() { return fromEnv }
        if let saved = readConfig() { return saved }
        return nil
    }

    private static func resolveFromEnvironment() -> Resolved? {
        let env = ProcessInfo.processInfo.environment
        guard let key = env["PASSY_API_KEY"], !key.isEmpty else { return nil }
        let raw = env["PASSY_GATEWAY_URL"] ?? defaultBaseURL.absoluteString
        guard let url = URL(string: raw) else { return nil }
        return Resolved(baseURL: url, apiKey: key, source: .environment)
    }

    // MARK: Config file

    private struct Stored: Codable {
        var baseURL: String
        var apiKey: String
        /// Optional, so a config written before traces existed still decodes. The key
        /// here is a Laminar *project* key, not an ingest key: it is what makes span
        /// reads possible, and an ingest-only key answers 404.
        var laminarURL: String?
        var laminarKey: String?

        /// Per-card trace endpoints, keyed by API key id.
        ///
        /// The gateway stores the *export* half (a card's spans go to that card's
        /// project) and never hands the secret back, so the panel keeps its own copy:
        /// reading a span tree needs the project key, and a collector that would
        /// return it on demand would be returning a secret to anyone holding the card.
        /// Old configs decode with this nil.
        var cardTraces: [String: CardTraces]?
    }

    /// One card's trace settings. `url` is the OTLP endpoint as typed (`…/v1/traces`);
    /// `key` is the project key used both as the export header and for span reads.
    struct CardTraces: Codable, Sendable, Equatable {
        var url: String
        var key: String
    }

    /// Set by the store once it knows which card it is running as, so the span reader
    /// (`TraceSpans`) can resolve the *right* project without being handed a store.
    static var activeCardId: String?

    private static func readConfig() -> Resolved? {
        guard let data = FileManager.default.contents(atPath: configFile.path),
              let stored = try? JSONDecoder().decode(Stored.self, from: data),
              !stored.apiKey.isEmpty,
              let url = URL(string: stored.baseURL)
        else { return nil }
        return Resolved(baseURL: url, apiKey: stored.apiKey, source: .config)
    }

    /// Writes `0600` and creates the directory `0700` — the key is a bearer
    /// credential, so group/other bits are never set even briefly.
    ///
    /// Every save reads first and rewrites one field, because there are now two
    /// independent credentials in this file and a whole-file overwrite would silently
    /// drop whichever one the other tab saved.
    static func save(baseURL: URL, apiKey: String) {
        var stored = readStored() ?? Stored(baseURL: baseURL.absoluteString, apiKey: apiKey)
        stored.baseURL = baseURL.absoluteString
        stored.apiKey = apiKey
        write(stored)
    }

    // MARK: Per-card traces

    static func cardTraces(for keyId: String) -> CardTraces? {
        guard let entry = readStored()?.cardTraces?[keyId] else { return nil }
        let url = entry.url.trimmingCharacters(in: .whitespacesAndNewlines)
        let key = entry.key.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !url.isEmpty, !key.isEmpty else { return nil }
        return CardTraces(url: url, key: key)
    }

    static func setCardTraces(_ traces: CardTraces?, for keyId: String) {
        var stored = readStored() ?? Stored(baseURL: defaultBaseURL.absoluteString, apiKey: "")
        var all = stored.cardTraces ?? [:]
        if let traces {
            all[keyId] = CardTraces(
                url: traces.url.trimmingCharacters(in: .whitespacesAndNewlines),
                key: traces.key.trimmingCharacters(in: .whitespacesAndNewlines)
            )
        } else {
            all[keyId] = nil
        }
        stored.cardTraces = all.isEmpty ? nil : all
        write(stored)
    }

    /// The OTLP endpoint split into what the reader needs: the collector's base URL.
    /// A saved endpoint is the *ingest* URL (`https://otlp.abslm.nl/v1/traces`); the
    /// SQL API the panel reads lives at the same origin, so the path is dropped and
    /// the read path appends its own.
    static func collectorBase(from endpoint: String) -> URL? {
        guard let url = URL(string: endpoint.trimmingCharacters(in: .whitespacesAndNewlines)),
              let scheme = url.scheme, scheme == "https" || scheme == "http",
              let host = url.host
        else { return nil }
        var parts = URLComponents()
        parts.scheme = scheme
        parts.host = host
        parts.port = url.port
        return parts.url
    }

    static func saveLaminar(url: String, key: String) {
        var stored = readStored() ?? Stored(baseURL: defaultBaseURL.absoluteString, apiKey: "")
        stored.laminarURL = url.isEmpty ? nil : url
        stored.laminarKey = key.isEmpty ? nil : key
        write(stored)
    }

    private static func readStored() -> Stored? {
        guard let data = FileManager.default.contents(atPath: configFile.path) else { return nil }
        return try? JSONDecoder().decode(Stored.self, from: data)
    }

    private static func write(_ stored: Stored) {
        guard let data = try? JSONEncoder().encode(stored) else { return }

        try? FileManager.default.createDirectory(
            at: configDirectory,
            withIntermediateDirectories: true,
            attributes: [.posixPermissions: 0o700]
        )
        try? data.write(to: configFile, options: [.atomic])
        try? FileManager.default.setAttributes(
            [.posixPermissions: 0o600],
            ofItemAtPath: configFile.path
        )
    }

    static func forget() {
        try? FileManager.default.removeItem(at: configFile)
    }

    static var hasSavedKey: Bool { readConfig() != nil }

    /// `passy_SF8Sn…IG7x4` — enough to recognise which key is live without putting it
    /// back on screen in full, which a stored secret does not need.
    static var maskedSavedKey: String {
        guard let key = readConfig()?.apiKey, !key.isEmpty else { return "none" }
        guard key.count > 12 else { return "••••" }
        return "\(key.prefix(7))…\(key.suffix(4))"
    }

    // MARK: Laminar (trace reads)

    /// Where span trees are read from. Environment first, for the same reason as the
    /// API key above: a snapshot or a test must be able to point somewhere else without
    /// touching saved state.
    static func laminar() -> Laminar.Config? {
        let env = ProcessInfo.processInfo.environment
        if let raw = env["PASSY_LAMINAR_URL"], let key = env["PASSY_LAMINAR_KEY"],
           !raw.isEmpty, !key.isEmpty, let url = URL(string: raw) {
            return Laminar.Config(baseURL: url, apiKey: key)
        }
        // The card's own project first: a card that names a collector is read from
        // that collector, or its spans would be looked for in a project they were
        // never sent to.
        if let cardId = activeCardId, let card = cardTraces(for: cardId),
           let base = collectorBase(from: card.url) {
            return Laminar.Config(baseURL: base, apiKey: card.key)
        }
        guard let stored = readStored(),
              let raw = stored.laminarURL, let key = stored.laminarKey,
              !raw.isEmpty, !key.isEmpty, let url = URL(string: raw)
        else { return nil }
        return Laminar.Config(baseURL: url, apiKey: key)
    }

    static var hasLaminarKey: Bool { laminar() != nil }

    static func storedLaminarURL() -> String {
        if let raw = readStored()?.laminarURL, !raw.isEmpty { return raw }
        return Laminar.defaultBaseURL.absoluteString
    }

    // MARK: Base URL default

    /// The Passy API. This is the app's own backend — the popover is a client of
    /// the Passy API, not a second frontend for the Manifest dashboard.
    /// The dotted quad, deliberately, not `localhost`.
    ///
    /// `localhost` resolves to both loopback families, and on this machine a second
    /// process bound IPv6 `*:3201` while the gateway held IPv4 `127.0.0.1:3201` — so the
    /// panel silently read somebody else's server on the same port number. A literal
    /// address has one meaning, and a port that is taken now *fails* instead of lying.
    static let defaultBaseURL = URL(string: "http://127.0.0.1:3201")!

    static func storedBaseURL() -> URL {
        if let saved = readConfig(), let url = URL(string: saved.baseURL.absoluteString) {
            return url
        }
        return defaultBaseURL
    }
}
