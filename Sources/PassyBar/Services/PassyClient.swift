import Foundation

/// The API's own error shape: `{"error": {"message": "…"}}`. Declared at file
/// scope because a type cannot be nested in a generic function.
struct APIErrorEnvelope: Decodable {
    struct Inner: Decodable { var message: String }
    var error: Inner
}

/// The Passy API client — the app's only backend.
///
/// Transport lives in ``HTTP`` so retry and decoding behaviour is written once.
/// Every payload type declares explicit `CodingKeys`: `.convertFromSnakeCase`
/// capitalises digits (`sparkline_7d` → `sparkline7D`) and silently nils the
/// field, which is exactly the bug that emptied the first version of this app.
struct MissingProvider: Sendable, Equatable, Identifiable {
    var name: String
    /// A status code like "401", or a word: "no-key", "timeout", "error".
    var reason: String
    var id: String { name }

    /// What the reason means, in the words a person can act on.
    var explanation: String {
        switch reason {
        case "401", "403": return "key refused"
        case "no-key": return "no key stored"
        case "timeout": return "timed out"
        case "404": return "no model list"
        case "429": return "rate limited"
        case "": return "no models"
        default:
            if reason.hasPrefix("5") { return "vendor error" }
            return "no models"
        }
    }
}

enum HTTP {

    static let session: URLSession = {
        let cfg = URLSessionConfiguration.ephemeral
        cfg.timeoutIntervalForRequest = 30
        cfg.requestCachePolicy = .reloadIgnoringLocalCacheData
        return URLSession(configuration: cfg)
    }()

    enum Failure: LocalizedError {
        case badURL
        case transport
        case unauthorized
        case http(Int, String)

        var errorDescription: String? {
            switch self {
            case .badURL: "That URL isn't valid."
            case .transport: "Couldn't reach the server."
            case .unauthorized: "The server rejected the key."
            case let .http(code, body):
                // When the server said what went wrong, its sentence is the whole message.
                // "Server returned 504: the sign-in timed out" repeated the same fact twice and
                // put a number in front of a sentence that was already short.
                body.isEmpty ? "The server answered \(code)." : body
            }
        }
    }

    /// Joins a base and a path *without* touching the path's escapes.
    ///
    /// `appendingPathComponent` percent-encodes its argument, so a path that already
    /// carried an escaped segment came out doubly escaped: `/v1/models/aws%2Dbedrock…`
    /// became `aws%252Dbedrock`, the server read the literal `%2D` as part of the model
    /// id, and every enable/disable answered 404 — a switch that could turn a model off
    /// and never back on.
    static func url(base: URL, path: String) throws -> URL {
        var root = base.absoluteString
        while root.hasSuffix("/") { root.removeLast() }
        guard let url = URL(string: root + "/" + path) else { throw Failure.badURL }
        return url
    }

    /// A GET whose answer is the file itself. The export is a document someone opens, so it
    /// travels as bytes: decoding it here and encoding it again would be a second shape to
    /// keep in step with the one the gateway writes.
    static func raw(base: URL, path: String, headers: [String: String]) async throws -> Data {
        var req = URLRequest(url: try url(base: base, path: path))
        for (field, value) in headers { req.setValue(value, forHTTPHeaderField: field) }
        req.setValue("application/json", forHTTPHeaderField: "Accept")
        req.setValue("PassyBar/1.0", forHTTPHeaderField: "User-Agent")
        let (data, response) = try await session.data(for: req)
        guard let http = response as? HTTPURLResponse else { throw Failure.transport }
        switch http.statusCode {
        case 200...299:
            return data
        case 401, 403:
            throw Failure.unauthorized
        default:
            throw Failure.http(http.statusCode, String(data: data.prefix(200), encoding: .utf8) ?? "")
        }
    }

    static func get<T: Decodable & Sendable>(
        base: URL,
        path: String,
        query: [URLQueryItem] = [],
        headers: [String: String],
        as type: T.Type
    ) async throws -> T {
        var comps = URLComponents(url: try url(base: base, path: path), resolvingAgainstBaseURL: false)
        comps?.queryItems = query.isEmpty ? nil : query
        guard let url = comps?.url else { throw Failure.badURL }

        var req = URLRequest(url: url)
        for (field, value) in headers { req.setValue(value, forHTTPHeaderField: field) }
        req.setValue("application/json", forHTTPHeaderField: "Accept")
        req.setValue("PassyBar/1.0", forHTTPHeaderField: "User-Agent")

        let (data, response) = try await session.data(for: req)
        guard let http = response as? HTTPURLResponse else { throw Failure.transport }
        switch http.statusCode {
        case 200...299:
            do {
                return try decoder.decode(T.self, from: data)
            } catch {
                // Carry the path: a payload-shape change should read as
                // "v1/usage: missing field", not a generic parse error.
                throw Failure.http(http.statusCode, "\(path): \(error)")
            }
        case 401, 403:
            throw Failure.unauthorized
        default:
            throw Failure.http(http.statusCode, String(data: data.prefix(200), encoding: .utf8) ?? "")
        }
    }

    /// The connections a catalogue answered without, and why.
    ///
    /// `/v1/models` and `/v1/catalogue` are OpenAI-shaped, and a connection whose key the
    /// vendor refused contributes no rows rather than an error: the body is a shorter list
    /// and nothing in it says a whole plan went missing. The gateway names those connections
    /// in a header, which is how a caller can tell "this plan serves nothing" from "this plan
    /// could not be asked" — the second is the one worth showing.

    static let missingHeader = "X-Passy-Mi-Missing-Providers"

    /// `Name` or `Name=reason`, comma separated. A bare name is what an older gateway sent.
    static func missingProviders(in http: HTTPURLResponse) -> [MissingProvider] {
        guard let raw = http.value(forHTTPHeaderField: missingHeader), !raw.isEmpty else { return [] }
        return raw.split(separator: ",").compactMap { piece in
            let parts = piece.trimmingCharacters(in: .whitespaces).split(separator: "=", maxSplits: 1)
            guard let name = parts.first.map(String.init), !name.isEmpty else { return nil }
            let reason = parts.count > 1 ? String(parts[1]) : ""
            return MissingProvider(name: name, reason: reason)
        }
    }

    /// A GET that keeps the response's missing-connection header alongside the body.
    static func getReportingMissing<T: Decodable & Sendable>(
        base: URL,
        path: String,
        headers: [String: String],
        as type: T.Type
    ) async throws -> (value: T, missing: [MissingProvider]) {
        var comps = URLComponents(url: try url(base: base, path: path), resolvingAgainstBaseURL: false)
        comps?.queryItems = nil
        guard let target = comps?.url else { throw Failure.badURL }
        var req = URLRequest(url: target)
        for (field, value) in headers { req.setValue(value, forHTTPHeaderField: field) }
        req.setValue("application/json", forHTTPHeaderField: "Accept")
        req.setValue("PassyBar/1.0", forHTTPHeaderField: "User-Agent")
        let (data, response) = try await session.data(for: req)
        guard let http = response as? HTTPURLResponse else { throw Failure.transport }
        guard (200...299).contains(http.statusCode) else {
            if http.statusCode == 401 || http.statusCode == 403 { throw Failure.unauthorized }
            throw Failure.http(http.statusCode, String(data: data.prefix(200), encoding: .utf8) ?? "")
        }
        do {
            return (try decoder.decode(T.self, from: data), missingProviders(in: http))
        } catch {
            throw Failure.http(http.statusCode, "\(path): \(error)")
        }
    }

    /// Body-carrying request. Kept separate from `get` so the retry/decode
    /// behaviour stays in one place per verb rather than branching on a flag.
    static func send<Body: Encodable & Sendable, T: Decodable & Sendable>(
        _ method: String,
        base: URL,
        path: String,
        body: Body?,
        headers: [String: String],
        timeout: TimeInterval? = nil,
        as type: T.Type
    ) async throws -> T {
        let data = try await sendData(
            method, base: base, path: path, body: body, headers: headers, timeout: timeout
        )
        do { return try decoder.decode(T.self, from: data) }
        catch { throw Failure.http(200, "\(path): \(error)") }
    }

    /// The same request, stopping at the bytes. One route answers in two shapes (a sign-in
    /// that imported a login, or one that opened a browser) and only the caller knows how to
    /// tell them apart.
    static func sendData<Body: Encodable & Sendable>(
        _ method: String,
        base: URL,
        path: String,
        body: Body?,
        headers: [String: String],
        timeout: TimeInterval? = nil
    ) async throws -> Data {
        var req = URLRequest(url: try url(base: base, path: path))
        // A sign-in waits for a browser tab, which is minutes, not the transport's 30s.
        if let timeout { req.timeoutInterval = timeout }
        req.httpMethod = method
        for (field, value) in headers { req.setValue(value, forHTTPHeaderField: field) }
        req.setValue("application/json", forHTTPHeaderField: "Accept")
        req.setValue("PassyBar/1.0", forHTTPHeaderField: "User-Agent")
        if let body {
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
            req.httpBody = try JSONEncoder().encode(body)
        }

        let (data, response) = try await session.data(for: req)
        guard let http = response as? HTTPURLResponse else { throw Failure.transport }
        switch http.statusCode {
        case 200...299:
            return data
        case 401: throw Failure.unauthorized
        default:
            // Every refusal this gateway writes carries `{"error":{"message":…}}` — our own
            // policy rejections, a sign-in that timed out, a provider that said no. Reading
            // it is the difference between a sentence and a JSON blob in a 430-point panel.
            let message = (try? decoder.decode(APIErrorEnvelope.self, from: data))?.error.message
            throw Failure.http(http.statusCode, message ?? String(data: data.prefix(200), encoding: .utf8) ?? "")
        }
    }

    static let decoder: JSONDecoder = {
        let d = JSONDecoder()
        d.keyDecodingStrategy = .useDefaultKeys
        return d
    }()
}

actor PassyClient {

    private let base: URL
    private let key: String

    init(baseURL: URL, apiKey: String) {
        self.base = baseURL
        self.key = apiKey
    }

    private func get<T: Decodable & Sendable>(
        _ path: String,
        query: [URLQueryItem] = [],
        as: T.Type
    ) async throws -> T {
        try await HTTP.get(
            base: base, path: path, query: query,
            headers: ["Authorization": "Bearer \(key)"],
            as: T.self
        )
    }

    // MARK: Catalogue

    struct ListPayload<T: Decodable & Sendable>: Decodable, Sendable {
        var data: [T]
    }

    struct ModelList: Decodable {
        var data: [Model]
        enum CodingKeys: String, CodingKey { case data }
    }

    struct Model: Decodable {
        var id: String
        var ownedBy: String?
        var name: String?
        var family: String?
        var architecture: Architecture?
        /// What the model accepts, written on the model itself. Our own gateway answers
        /// this way, and it is the same field the agent harnesses read: a vision model
        /// that says nothing here is a vision model nobody attaches an image to.
        var inputModalities: [String]?
        var providers: [Provider]?
        var pricing: Pricing?
        var contextLength: Int?
        var free: Bool?
        /// Only ever sent as `true` by the gateway; absent means callable.
        var disabled: Bool?
        /// The panel's own answer about a switch: `false` is a model a person switched off.
        /// Sent only on `/v1/catalogue`, because the agent's list does not carry it at all.
        var enabled: Bool?

        enum CodingKeys: String, CodingKey {
            case id, name, family, architecture, providers, pricing, free, disabled, enabled
            case ownedBy = "owned_by"
            case contextLength = "context_length"
            case inputModalities = "input_modalities"
        }

        struct Architecture: Decodable {
            var inputModalities: [String]?
            var outputModalities: [String]?
            enum CodingKeys: String, CodingKey {
                case inputModalities = "input_modalities"
                case outputModalities = "output_modalities"
            }
        }

        struct Provider: Decodable {
            var providerId: String?
            /// The connection row itself. The vendor slug is not enough: two custom
            /// connections share one slug, and a card names connection ids. Reading this
            /// lets the Models page say which card routes a model.
            var connectionId: String?
            /// The connection's own name, when the gateway sends one. This gateway does:
            /// a card can reach two connections of the same kind, and "openai" alone
            /// would not say which.
            var name: String?
            var vision: Bool?
            var streaming: Bool?
            /// Accepts a thinking/reasoning request mode. Per-provider upstream, so a
            /// model counts as thinking-capable if any route to it is.
            var reasoning: Bool?
            // The gateway spells this `provider_id`. Without the mapping the field decoded
            // as nil on every row, and the page fell back to `owned_by`, the model's own
            // upstream path, so every model behind one connection was credited to whichever
            // vendor the model happened to travel through.
            enum CodingKeys: String, CodingKey {
                case providerId = "provider_id"
                case connectionId = "connection_id"
                case vision, streaming, reasoning, name
            }
        }

        struct Pricing: Decodable {
            var prompt: String?
            var completion: String?
            /// The OpenAI-shaped spelling, already per million tokens.
            var input: String?
            var output: String?
            enum CodingKeys: String, CodingKey { case prompt, completion, input, output }

            var promptValue: Double? { prompt.flatMap(Double.init) }

            /// Per million tokens, whichever spelling the provider used: `prompt`/`completion`
            /// arrive per token and `input`/`output` per million.
            var inputPerMTok: Double? {
                if let input, let value = Double(input) { return value }
                return prompt.flatMap(Double.init).map { $0 * 1_000_000 }
            }

            var outputPerMTok: Double? {
                if let output, let value = Double(output) { return value }
                return completion.flatMap(Double.init).map { $0 * 1_000_000 }
            }
        }

        /// Vision is declared three ways upstream (the model, its architecture, its
        /// providers); any of them is evidence.
        var supportsImage: Bool {
            for mods in [inputModalities, architecture?.inputModalities] {
                if let mods, mods.contains("image") { return true }
            }
            return providers?.contains { $0.vision == true } ?? false
        }

        /// Only the provider list carries this; `supported_parameters` is empty for every
        /// model in the catalogue, so a flag OR-fold is the whole signal.
        var supportsThinking: Bool {
            providers?.contains { $0.reasoning == true } ?? false
        }
    }

    // MARK: Usage

    struct Usage: Decodable {
        var range: String
        var summary: Summary
        var byModel: [ModelRow]
        /// The same range at the grain the spend ring is cut by: one entry per credential,
        /// card and model. Complete, so an all-time ring is all time rather than the newest
        /// forty requests.
        var byKey: [KeyRow]?
        var byDay: [DayRow]

        enum CodingKeys: String, CodingKey {
            case range, summary
            case byModel = "by_model"
            case byKey = "by_key"
            case byDay = "by_day"
        }

        struct KeyRow: Decodable {
            var keyId: String?
            var cardId: String?
            var provider: String?
            var model: String
            var tokens: Double
            var input: Double?
            var output: Double?
            var cacheRead: Double?
            var cacheWrite: Double?
            var requests: Double
            var cost: Double
            var sharePct: Double?
            /// The same figures split by day, so a window of the ledger is drawn from one
            /// complete read rather than from a sample of the newest rows.
            var days: [KeyDay]?

            enum CodingKeys: String, CodingKey {
                case provider, model, tokens, input, output, requests, cost, days
                case keyId = "key_id"
                case cardId = "card_id"
                case cacheRead = "cache_read"
                case cacheWrite = "cache_write"
                case sharePct = "share_pct"
            }

            struct KeyDay: Decodable {
                var day: String
                var tokens: Double
                var requests: Double
                var cost: Double
            }
        }

        struct Summary: Decodable {
            var inputTokens: Double
            var outputTokens: Double
            var totalTokens: Double
            var requests: Double
            var cost: Double
            var listCost: Double

            enum CodingKeys: String, CodingKey {
                case requests, cost
                case inputTokens = "input_tokens"
                case outputTokens = "output_tokens"
                case totalTokens = "total_tokens"
                case listCost = "list_cost"
            }
        }

        struct ModelRow: Decodable {
            var model: String
            var tokens: Double
            var requests: Double
            var cost: Double
            var sharePct: Double
            /// The split the gateway records. Optional because a payload written before
            /// the ledger kept cache counts has none, and a required field would fail
            /// the whole read over one missing column.
            var input: Double?
            var cacheRead: Double?
            var cacheWrite: Double?
            var output: Double?

            enum CodingKeys: String, CodingKey {
                case model, tokens, requests, cost, input, output
                case sharePct = "share_pct"
                case cacheRead = "cache_read"
                case cacheWrite = "cache_write"
            }
        }

        struct DayRow: Decodable {
            var day: String
            var tokens: Double
            var requests: Double
            var cost: Double
            enum CodingKeys: String, CodingKey { case day, tokens, requests, cost }
        }
    }

    struct Activity: Decodable {
        var data: [Row]
        /// How many rows the range holds. A list is a page, never the whole ledger, and the
        /// page says which it is rather than presenting forty rows as everything there is.
        var total: Int?
        var truncated: Bool?
        enum CodingKeys: String, CodingKey { case data, total, truncated }

        struct Row: Decodable {
            var id: String
            var createdAt: String
            var model: String
            var inputTokens: Double
            var outputTokens: Double
            var totalTokens: Double
            var cost: Double
            var type: String?
            var requestId: String?
            /// The id this call's span carries in a collector, derived server-side from
            /// `request_id`. Nil for rows recorded before that column was written.
            var traceId: String?
            /// The credential that paid for this call, which is what names the connection it
            /// went through. Absent on rows written before the gateway exposed it.
            var keyId: String?
            /// Cache tokens the provider billed for. The ledger keeps them, so the panel can
            /// show them without asking a span.
            var cacheRead: Double?
            var cacheWrite: Double?
            var isSpillover: Bool?

            enum CodingKeys: String, CodingKey {
                case id, model, cost, type
                case createdAt = "created_at"
                case inputTokens = "input_tokens"
                case outputTokens = "output_tokens"
                case totalTokens = "total_tokens"
                case requestId = "request_id"
                case traceId = "trace_id"
                case keyId = "key_id"
                case cacheRead = "cache_read_tokens"
                case cacheWrite = "cache_write_tokens"
                case isSpillover = "is_spillover"
            }
        }
    }

    // MARK: Series

    struct Series: Decodable {
        var range: String
        var bucket: String
        var models: [String]
        var buckets: [Bucket]

        enum CodingKeys: String, CodingKey { case range, bucket, models, buckets }

        struct Bucket: Decodable, Identifiable {
            var id: String { start }
            var start: String
            var label: String
            var tokens: Double
            var requests: Double
            var cost: Double
            var segments: [Segment]

            enum CodingKeys: String, CodingKey {
                case start, label, tokens, requests, cost, segments
            }
        }

        struct Segment: Decodable {
            var model: String
            var tokens: Double
            var requests: Double
            var cost: Double
            enum CodingKeys: String, CodingKey { case model, tokens, requests, cost }
        }
    }

    // MARK: API keys

    struct KeyList: Decodable {
        var data: [KeyRow]
        enum CodingKeys: String, CodingKey { case data }
    }

    /// A key as the API reports it. There is deliberately no `token` field:
    /// tokens are stored AES-encrypted and only ever returned at creation.
    struct KeyRow: Codable, Identifiable {
        var id: String
        var name: String
        var status: String
        var createdAt: String
        var lastUsedAt: String?
        var usageLimit: Double?
        var spent: Double
        var isSelf: Bool
        var isChild: Bool
        var isTrial: Bool
        var tokens: Double
        var cost: Double
        var requests: Double

        enum CodingKeys: String, CodingKey {
            case id, name, status, spent, tokens, cost, requests
            case createdAt = "created_at"
            case lastUsedAt = "last_used_at"
            case usageLimit = "usage_limit"
            case isSelf = "is_self"
            case isChild = "is_child"
            case isTrial = "is_trial"
        }

        var isActive: Bool { status == "active" }
    }

    struct CreatedKey: Decodable {
        var key: Payload
        enum CodingKeys: String, CodingKey { case key }

        struct Payload: Decodable {
            var id: String
            var name: String
            /// The only time this exists client-side. Never refetchable.
            var token: String
            var usageLimit: Double?
            enum CodingKeys: String, CodingKey {
                case id, name, token
                case usageLimit = "usage_limit"
            }
        }
    }

    struct NewKey: Encodable, Sendable {
        var name: String
        var usageLimit: Double?
        /// The connections this card may use, by id. Empty means every connection, which is
        /// what an unscoped card has always meant. Omitting the field entirely — which this
        /// used to do — made every card created from the panel reach every provider, however
        /// carefully the page had been ticked.
        var providers: [String]?
        /// The collectors this card's traffic feeds. Empty means every enabled sink.
        var sinks: [String]?
        enum CodingKeys: String, CodingKey {
            case name
            case usageLimit = "usageLimit"
            case providers, sinks
        }
    }

    struct StatusChange: Decodable {
        var id: String
        var status: String
        enum CodingKeys: String, CodingKey { case id, status }
    }

    // MARK: Endpoints

    func models() async throws -> [Model] {
        let answer = try await HTTP.getReportingMissing(
            base: base, path: "v1/models",
            headers: ["Authorization": "Bearer \(key)"], as: ModelList.self
        )
        missing = answer.missing
        return answer.value.data
    }

    /// The same catalogue, unscoped, behind the gateway key: what this install can route.
    /// `models()` is the agent's view and needs a card key, which the panel does not have.
    func catalogue() async throws -> [Model] {
        let answer = try await HTTP.getReportingMissing(
            base: base, path: "v1/catalogue",
            headers: ["Authorization": "Bearer \(key)"], as: ModelList.self
        )
        missing = answer.missing
        return answer.value.data
    }

    /// Which connections the last catalogue read found nothing for. Read once for a page.
    private(set) var missing: [MissingProvider] = []

    /// The window a read covers: a preset, or an explicit pair of days.
    ///
    /// One type instead of a string per call site means the calendar and the presets
    /// cannot drift into asking for two different spans in the same render.
    struct Window: Equatable, Sendable {
        var preset: String
        /// Set by the calendar. Empty days mean "the preset applies".
        var from: String?
        var to: String?

        var query: [URLQueryItem] {
            if let from, let to {
                return [.init(name: "from", value: from), .init(name: "to", value: to)]
            }
            return [.init(name: "range", value: preset)]
        }

        static func last(_ preset: String) -> Window { Window(preset: preset, from: nil, to: nil) }
    }

    func usage(window: Window) async throws -> Usage {
        try await get("v1/usage", query: window.query, as: Usage.self)
    }

    func activity(window: Window, limit: Int = 40) async throws -> Activity {
        try await get(
            "v1/usage/activity",
            query: window.query + [.init(name: "limit", value: "\(limit)")],
            as: Activity.self
        )
    }

    func series(window: Window, buckets: Int = 24) async throws -> Series {
        try await get(
            "v1/usage/series",
            query: window.query + [.init(name: "buckets", value: "\(buckets)")],
            as: Series.self
        )
    }

    func keys() async throws -> [KeyRow] {
        try await get("v1/keys", as: KeyList.self).data
    }

    /// Key mutations are slower than reads (an insert plus a re-list), so they
    /// get their own request that isn't bound to the read timeout.
    private func mutate<Body: Encodable & Sendable, T: Decodable & Sendable>(
        _ method: String, path: String, body: Body?, timeout: TimeInterval? = nil, as: T.Type
    ) async throws -> T {
        try await HTTP.send(
            method, base: base, path: path, body: body,
            headers: ["Authorization": "Bearer \(key)"], timeout: timeout, as: T.self
        )
    }

    private func mutateData<Body: Encodable & Sendable>(
        _ method: String, path: String, body: Body?, timeout: TimeInterval? = nil
    ) async throws -> Data {
        try await HTTP.sendData(
            method, base: base, path: path, body: body,
            headers: ["Authorization": "Bearer \(key)"], timeout: timeout
        )
    }

    /// Every endpoint in this API answers under one `data` key.
    struct Envelope<T: Decodable & Sendable>: Decodable, Sendable {
        var data: T
    }

    /// Creates a child key. The returned token is the only copy — the server
    /// keeps an encrypted form it cannot read back.
    func createKey(
        name: String, usageLimit: Double?, providers: [String] = []
    ) async throws -> CreatedKey.Payload {
        try await mutate(
            "POST", path: "v1/keys",
            body: NewKey(name: name, usageLimit: usageLimit, providers: providers),
            as: CreatedKey.self
        ).key
    }

    // MARK: Providers

    /// One upstream credential. `kind` is stored server-side at write time, because
    /// the token is encrypted and cannot be re-inspected to work it out later.
    struct ProviderRow: Codable, Identifiable, Sendable {
        var id: String
        var provider: String
        var name: String
        var status: String
        var kind: String
        var baseUrl: String?
        var limitType: String
        var limitAmount: Double?
        var currentUsage: Double
        var models: Int
        var hint: String?
        /// "oauth" for a subscription login imported from a CLI; absent or "key" for a
        /// pasted API key. The two are different credentials, not different labels.
        var auth: String?
        var account: String?
        /// The plan behind a subscription credential ("max", "pro"). The document keeps the
        /// account only, so this is the gateway's answer and the only place a plan name is.
        var plan: String?
        var login: String?
        var expires: String?
        /// The last four characters of the stored key. Absent for connections saved
        /// before the gateway recorded one.
        var tail: String?
        /// The handle this connection's models are addressed by (`claude/...`).
        var nick: String?
        /// The handle was deliberately cleared, so the ids keep the vendor's own spelling.
        var noPrefix: Bool?
        /// The credential id behind this connection, which is what a ledger row records.
        var keyId: String?
        /// "missing" when the gateway cannot read the secret this connection needs. A
        /// connection in that state lists itself but fails every request, so the panel has
        /// to be able to say so rather than counting it as connected.
        var keyState: String?
        /// The gateway refused to refresh this subscription's login, so the plan is not
        /// usable until somebody signs in again. The credential is still stored, which is
        /// why the file cannot answer this and the gateway must.
        var needsLogin: Bool?
        var createdAt: String

        enum CodingKeys: String, CodingKey {
            case id, provider, name, status, kind, models, hint
            case baseUrl = "base_url"
            case tail, nick, auth, account, login, expires, plan
            case noPrefix = "no_prefix"
            case keyState = "key_state"
            case needsLogin = "needs_login"
            case keyId = "key_id"
            case limitType = "limit_type"
            case limitAmount = "limit_amount"
            case currentUsage = "current_usage"
            case createdAt = "created_at"
        }

        /// Whether this connection is a plan (a subscription token) rather than a metered
        /// API key.
        ///
        /// Asked of the catalogue, not of the gateway. The gateway used to answer this with
        /// a `kind` field that only ever said "subscription" for its own hosted provider,
        /// so every real plan — Claude Max, ChatGPT Pro, GLM Coding — filed under
        /// usage-based and the two halves of the page were wrong. Which providers are plans
        /// is a fact this panel already carries.
        /// A login imported from a CLI, rather than a pasted key.
        var isOAuth: Bool { auth == "oauth" }
        var isSubscription: Bool {
            ProviderCatalogue.group(for: provider) == .subscription
        }
        var isActive: Bool { status == "active" }
    }

    struct ProviderList: Decodable, Sendable {
        var data: [ProviderRow]
    }

    struct NewProvider: Encodable, Sendable {
        var provider: String
        var token: String
        var name: String?
        var baseUrl: String?
        var kind: String?
    }

    struct StoredProvider: Decodable, Sendable {
        var data: Payload
        struct Payload: Decodable, Sendable {
            var id: String
            var provider: String
            var name: String
            var kind: String
            var masked: String
            var replaced: Bool
            /// What the endpoint said when the gateway asked it for its models, at the moment
            /// it was added. A key the endpoint refuses is a connection that looks exactly
            /// like a working one until the first request, so the answer travels back with
            /// the create rather than being discovered later.
            var checked: Checked?

            struct Checked: Decodable, Sendable {
                var ok: Bool
                /// A sentence for the panel, starting with what the endpoint did.
                var message: String?
                var models: Int?
            }
        }
    }


    func providers() async throws -> [ProviderRow] {
        try await get("v1/providers", as: ProviderList.self).data
    }

    /// Tokens per quota window, per provider connection.
    struct LimitWindow: Codable, Sendable, Identifiable {
        var key: String
        var usedTokens: Double
        var usedCost: Double
        var requests: Double
        var capTokens: Double?

        var id: String { key }

        enum CodingKeys: String, CodingKey {
            case key, requests
            case usedTokens = "used_tokens"
            case usedCost = "used_cost"
            case capTokens = "cap_tokens"
        }
    }

    /// Limits you can spend to reset a window early — a plan benefit, and the one figure on
    /// a provider usage page that is a *count* rather than a percentage. Optional all the
    /// way down: a gateway that does not track them simply omits the field.
    struct ResetCredits: Codable, Sendable {
        var count: Int
        var nextExpiresAt: String?

        enum CodingKeys: String, CodingKey {
            case count
            case nextExpiresAt = "next_expires_at"
        }
    }

    struct ProviderLimit: Codable, Sendable, Identifiable {
        var provider: String
        var capAmount: Double?
        var capWindow: String?
        var windows: [LimitWindow]
        var resetCredits: ResetCredits?

        var id: String { provider }

        enum CodingKeys: String, CodingKey {
            case provider, windows
            case capAmount = "cap_amount"
            case capWindow = "cap_window"
            case resetCredits = "reset_credits"
        }
    }

    struct LimitList: Decodable, Sendable {
        var providers: [ProviderLimit]
    }

    func limits() async throws -> [ProviderLimit] {
        try await get("v1/usage/limits", as: LimitList.self).providers
    }

    /// One allowance a vendor reports for a plan, in the vendor's own units.
    ///
    /// `used` is a percentage when the vendor reports a share, `limit` is set when it reports
    /// a count instead, and `kind` is the vendor's own window name ("five_hour", "seven_day",
    /// "primary"): the panel labels a window from that name rather than a table it would have
    /// to keep in step with four vendors.
    struct PlanWindow: Codable, Sendable, Identifiable {
        var provider: String
        var account: String?
        var plan: String?
        var kind: String
        /// The vendor's own name for a named allowance ("GPT-5.3-Codex-Spark"). Absent for the
        /// windows every account has, which the panel names from their length.
        var label: String?
        var used: Double
        var unit: String
        var resetsAt: String?
        /// How long this window lasts, in minutes, when the vendor stated it. The label is read
        /// from this rather than from `kind`: Codex calls a thirty day allowance "primary", and
        /// the name alone printed a month under the word Session.
        var spanMinutes: Int?
        var source: String?
        var confidence: String?

        var id: String { kind }

        enum CodingKeys: String, CodingKey {
            case provider, account, plan, kind, label, used, unit, source, confidence
            case resetsAt = "resets_at"
            case spanMinutes = "span_minutes"
        }
    }

    /// What one vendor answered about its plan, or why it could not be asked.
    struct PlanProvider: Codable, Sendable, Identifiable {
        var provider: String
        var account: String?
        var plan: String?
        var windows: [PlanWindow]?
        /// The vendor's own sentence about why it could not be read. One signed-out login
        /// must not empty the page, so this sits beside the providers that did answer.
        var error: String?
        /// What this provider's tokens would have cost at published pay-per-token rates.
        /// An equivalent, never a payment, and absent when nothing was priced.
        var valueUSD: Double?
        /// Tokens this period that carry no published price, so `valueUSD` is a floor.
        var unpricedTokens: Int?
        /// When a response through this gateway last reported a limit for this vendor. A
        /// refusal still says when its window resets, so this can be set while `error` is too.
        var observedAt: String?

        var id: String { provider }

        enum CodingKeys: String, CodingKey {
            case provider, account, plan, windows, error
            case valueUSD = "value_usd"
            case unpricedTokens = "unpriced_tokens"
            case observedAt = "observed_at"
        }
    }

    struct PlanPayload: Decodable, Sendable {
        var providers: [PlanProvider]
    }

    /// The vendors' own view of their plans. Additive on the same terms as the rest: a gateway
    /// without this route predates it, and that must not fail a load.
    func planWindows() async throws -> [PlanProvider] {
        try await get("v1/usage/plan", as: PlanPayload.self).providers
    }

    func addProvider(_ body: NewProvider) async throws -> StoredProvider.Payload {
        try await mutate("POST", path: "v1/providers", body: body, as: StoredProvider.self).data
    }

    /// Gives one connection its own name. Two rows of the same provider are otherwise
    /// indistinguishable; the name is the only thing that tells them apart.
    /// `noPrefix` is the emptied handle: the connection's models keep the ids its vendor gave
    /// them, which is what a provider that already names its own models wants. Sent as its own
    /// flag because an absent handle otherwise means "derive the family's name", and the two
    /// would be the same request.
    func renameProvider(
        _ id: String, name: String, nick: String? = nil, noPrefix: Bool = false
    ) async throws {
        struct Body: Encodable, Sendable {
            var name: String
            var nick: String?
            var noPrefix: Bool
        }
        struct Ack: Decodable, Sendable { struct D: Decodable, Sendable { var id: String }; var data: D }
        _ = try await mutate(
            "PATCH", path: "v1/providers/\(id)",
            body: Body(name: name, nick: nick, noPrefix: noPrefix), as: Ack.self
        )
    }

    /// Puts a secret back under a connection that is already in the document.
    ///
    /// Used to repair a connection whose key an older build wrote somewhere this gateway
    /// cannot read. Removing and re-adding it would also drop it from every card.
    func restoreProviderKey(id: String, token: String) async throws {
        struct Body: Encodable, Sendable { var token: String }
        struct Ack: Decodable, Sendable { struct D: Decodable, Sendable { var id: String }; var data: D }
        _ = try await mutate("PUT", path: "v1/providers/\(id)/key", body: Body(token: token), as: Ack.self)
    }

    /// Changes the address a custom connection talks to.
    ///
    /// The row keeps its spend, its cap and its card: only the URL moves. Answers what the
    /// new address said when it was asked for its models, so the page can quote it rather
    /// than claim the edit worked.
    func setProviderBaseURL(id: String, baseURL: String) async throws -> String? {
        struct Body: Encodable, Sendable { var baseUrl: String }
        struct Check: Decodable, Sendable {
            var ok: Bool?
            var models: Int?
            var message: String?
        }
        struct Ack: Decodable, Sendable {
            struct D: Decodable, Sendable {
                var id: String
                var baseUrl: String?
                var checked: Check?
            }
            var data: D
        }
        let ack = try await mutate(
            "PUT", path: "v1/providers/\(id)", body: Body(baseUrl: baseURL), as: Ack.self
        )
        guard let check = ack.data.checked else { return nil }
        if check.ok == true {
            // A model count is the endpoint saying it understood the address.
            if let models = check.models, models > 0 {
                return "Saved. The endpoint answered with \(models) models."
            }
            return "Saved. The endpoint answered."
        }
        return "Saved, but the endpoint did not answer: " + (check.message ?? "no reason given") + "."
    }

    /// Stores a pasted Claude setup token as a subscription.
    ///
    /// The one Claude path that does not need a browser: `claude setup-token` prints a
    /// long-lived bearer, and the gateway keeps it as a credential with no refresh behind
    /// it rather than as a login that would fail to renew.
    func submitSetupToken(provider: String, token: String) async throws -> BrowserPoll {
        struct Body: Encodable, Sendable { var provider: String; var token: String }
        struct Answer: Decodable, Sendable { var data: BrowserPoll }
        return try await mutate(
            "POST", path: "v1/providers/oauth/setup",
            body: Body(provider: provider, token: token), as: Answer.self
        ).data
    }

    /// Imports the subscription login this machine already has.
    ///
    /// The gateway reads the CLI's own credential file; nothing is pasted and no browser
    /// opens. A machine where that CLI was never signed in answers with the login to run.
    struct ImportedSubscription: Decodable, Sendable {
        var id: String
        var name: String
        var provider: String
        var account: String?
        var login: String?
        var expires: String?
    }

    /// A login found on this machine, connected or not.
    ///
    /// The panel asks before it offers anything, so a plan row can say what it found rather
    /// than presenting a button that fails when pressed.
    struct SubscriptionLogin: Decodable, Identifiable, Sendable {
        var login: String
        var provider: String
        var account: String?
        var plan: String?
        var valid: Bool
        var path: String?
        var routable: Bool
        var expires: String?
        var connected: Bool?
        var connectedAccount: String?

        var id: String { login }

        enum CodingKeys: String, CodingKey {
            case login, provider, account, plan, valid, path, routable, expires, connected
            case connectedAccount = "connected_account"
        }
    }

    func subscriptionLogins() async throws -> [SubscriptionLogin] {
        try await get("v1/providers/oauth", as: ListPayload<SubscriptionLogin>.self).data
    }

    func importSubscription(provider: String) async throws -> ImportedSubscription {
        struct Body: Encodable, Sendable { var provider: String }
        struct Ack: Decodable, Sendable { var data: ImportedSubscription }
        return try await mutate("POST", path: "v1/providers/oauth", body: Body(provider: provider), as: Ack.self).data
    }

    /// Uses this Mac's login, or creates one.
    ///
    /// The two cases answer with the same shape on purpose: whether the credential was
    /// already here or a browser just made it, the panel renders one imported connection.
    ///
    /// `another` is the third case: the CLI is signed in as an account that is already
    /// connected, and the person wants a different one on the same plan. The gateway then
    /// ignores what is there and waits for the sign-in to replace it.
    func beginLogin(provider: String, another: Bool = false) async throws -> LoginStart {
        struct Body: Encodable, Sendable {
            var provider: String
            var another: Bool?
        }
        let data = try await mutateData(
            "POST", path: "v1/providers/oauth/login",
            body: Body(provider: provider, another: another ? true : nil), timeout: 60
        )
        if let browser = (try? HTTP.decoder.decode(Envelope<BrowserSignIn>.self, from: data))?.data,
           browser.status == "browser" {
            return .browser(browser)
        }
        // A plan whose only door is a code typed into the vendor's page answers with the same
        // shape a browser start does, so it has to be recognised here rather than reported as a
        // broken connection: GitHub Copilot used to reach the import branch and fail.
        if let device = (try? HTTP.decoder.decode(Envelope<DeviceSignIn>.self, from: data))?.data,
           !device.userCode.isEmpty {
            return .device(device)
        }
        struct Imported: Decodable, Sendable { var data: ImportedSubscription }
        do { return .imported(try HTTP.decoder.decode(Imported.self, from: data).data) }
        catch { throw HTTP.Failure.http(200, "\(error)") }
    }

    /// Which of the two ways a sign-in started. The gateway imports a login this Mac
    /// already has, or opens a consent page and hands back a session to watch.
    enum LoginStart: Sendable {
        case imported(ImportedSubscription)
        case browser(BrowserSignIn)
        case device(DeviceSignIn)
    }

    // MARK: Device sign-in

    /// A code the person types into the provider's own page, and the session that watches
    /// for it. The gateway holds the session, so a second panel window sees the same
    /// pending sign-in instead of starting another one.
    struct DeviceSignIn: Decodable, Sendable {
        var session: String
        var provider: String
        var userCode: String
        var verifyURL: String
        var completeURL: String?
        var interval: Int
        var expiresIn: Int

        enum CodingKeys: String, CodingKey {
            case session, provider, interval
            case userCode = "user_code"
            case verifyURL = "verify_url"
            case completeURL = "complete_url"
            case expiresIn = "expires_in"
        }
    }

    func startDeviceSignIn(provider: String, name: String? = nil) async throws -> DeviceSignIn {
        struct Body: Encodable, Sendable {
            var provider: String
            var name: String?
        }
        struct Ack: Decodable, Sendable { var data: DeviceSignIn }
        return try await mutate(
            "POST", path: "v1/providers/oauth/device",
            body: Body(provider: provider, name: name), timeout: 45, as: Ack.self
        ).data
    }

    func pollDeviceSignIn(session: String) async throws -> BrowserPoll {
        struct Body: Encodable, Sendable { var session: String }
        struct Ack: Decodable, Sendable { var data: BrowserPoll }
        return try await mutate(
            "POST", path: "v1/providers/oauth/device/poll",
            body: Body(session: session), timeout: 45, as: Ack.self
        ).data
    }

    func cancelDeviceSignIn(session: String) async throws {
        struct Body: Encodable, Sendable { var session: String }
        struct Ack: Decodable, Sendable { struct D: Decodable, Sendable { var status: String }; var data: D }
        _ = try await mutate(
            "DELETE", path: "v1/providers/oauth/device",
            body: Body(session: session), as: Ack.self
        )
    }

    func setProvider(_ id: String, active: Bool) async throws -> StatusChange {
        struct Empty: Encodable, Sendable {}
        return try await mutate(
            "PATCH", path: "v1/providers/\(id)/\(active ? "enable" : "disable")",
            body: Optional<Empty>.none, as: StatusChange.self
        )
    }

    func removeProvider(_ id: String) async throws {
        struct Empty: Encodable, Sendable {}
        struct Ack: Decodable, Sendable { struct D: Decodable, Sendable { var id: String }; var data: D }
        _ = try await mutate(
            "DELETE", path: "v1/providers/\(id)",
            body: Optional<Empty>.none, as: Ack.self
        )
    }

    /// A sign-in that finishes in a browser tab the app opened.
    ///
    /// The gateway holds the callback port, so this is the same shape as the device flow:
    /// start, poll, cancel — only the middle of the sentence differs, a page instead of a
    /// code typed into one.
    struct BrowserSignIn: Decodable, Sendable {
        /// "browser" when this came from the sign-in route, nil from the browser route.
        var status: String?
        var session: String
        var provider: String
        var authorizeURL: String
        var interval: Int?
        /// True when the page ends on a code that can be pasted back (Claude does).
        var paste: Bool?

        enum CodingKeys: String, CodingKey {
            case status, session, provider, interval, paste
            case authorizeURL = "authorize_url"
        }
    }

    /// One answer from a browser or device sign-in in progress.
    struct BrowserPoll: Decodable, Sendable {
        var status: String
        var account: String?
        var message: String?
        var id: String?
        var name: String?
    }

    func startBrowserSignIn(provider: String, name: String? = nil) async throws -> BrowserSignIn {
        struct Body: Encodable, Sendable {
            var provider: String
            var name: String?
        }
        struct Ack: Decodable, Sendable { var data: BrowserSignIn }
        return try await mutate(
            "POST", path: "v1/providers/oauth/browser",
            body: Body(provider: provider, name: name), timeout: 30, as: Ack.self
        ).data
    }

    func pollBrowserSignIn(session: String) async throws -> BrowserPoll {
        struct Body: Encodable, Sendable { var session: String }
        struct Ack: Decodable, Sendable { var data: BrowserPoll }
        return try await mutate(
            "POST", path: "v1/providers/oauth/browser/poll",
            body: Body(session: session), timeout: 30, as: Ack.self
        ).data
    }

    /// Finishes the sign-in with the code the page displayed. The session stays open if the
    /// provider refuses it, because the tab is still valid and retyping is the fix.
    func submitBrowserCode(session: String, code: String) async throws -> BrowserPoll {
        struct Body: Encodable, Sendable {
            var session: String
            var code: String
        }
        struct Ack: Decodable, Sendable { var data: BrowserPoll }
        return try await mutate(
            "POST", path: "v1/providers/oauth/browser/code",
            body: Body(session: session, code: code), timeout: 45, as: Ack.self
        ).data
    }

    func cancelBrowserSignIn(session: String) async throws {
        struct Body: Encodable, Sendable { var session: String }
        struct Ack: Decodable, Sendable { struct D: Decodable, Sendable { var status: String }; var data: D }
        _ = try await mutate(
            "DELETE", path: "v1/providers/oauth/browser",
            body: Body(session: session), as: Ack.self
        )
    }

    // MARK: Trace export (OTLP)

    /// Where this organization shares its traces. The gateway emits the spans — only
    /// it sees a request's real duration — so this is configuration plus a test send,
    /// not a client-side exporter.
    struct TraceExport: Decodable, Sendable {
        var data: Target?
        var presets: [String: Preset]?

        struct Target: Decodable, Sendable {
            var endpoint: String
            var enabled: Bool
            var headerName: String
            var headerSet: Bool
            var lastExportAt: String?
            var lastError: String?

            enum CodingKeys: String, CodingKey {
                case endpoint, enabled
                case headerName = "header_name"
                case headerSet = "header_set"
                case lastExportAt = "last_export_at"
                case lastError = "last_error"
            }
        }

        struct Preset: Decodable, Sendable {
            var endpoint: String
            var headerName: String
            var hint: String
        }
    }

    struct TestExport: Decodable, Sendable {
        var data: Payload
        struct Payload: Decodable, Sendable {
            var delivered: Bool
            var spans: Int
            var endpoint: String
        }
    }

    struct NewTraceExport: Encodable, Sendable {
        var endpoint: String
        var headerName: String
        var headerValue: String
        var enabled: Bool
    }

    /// Every request and trace this machine kept, as the export file's own JSON. Returned as
    /// bytes rather than a decoded model: the file is what a person opens, and a model here
    /// would be a second shape to keep in step with the first.
    func historyExport() async throws -> Data {
        try await HTTP.raw(base: base, path: "v1/history", headers: ["Authorization": "Bearer \(key)"])
    }

    struct HistoryCounts: Decodable, Sendable {
        var counts: Counts
        struct Counts: Decodable, Sendable {
            var requests: Int
            var traces: Int
        }
    }

    /// How much there is to export, for the row that offers it.
    func historyCount() async throws -> HistoryCounts.Counts {
        try await get("v1/history", as: HistoryCounts.self).counts
    }

    func traceExport() async throws -> TraceExport {
        try await get("v1/traces/export", as: TraceExport.self)
    }

    @discardableResult
    func saveTraceExport(_ body: NewTraceExport) async throws -> TraceExport {
        try await mutate("PUT", path: "v1/traces/export", body: body, as: TraceExport.self)
    }

    func testTraceExport() async throws -> TestExport.Payload {
        struct Empty: Encodable, Sendable {}
        return try await mutate(
            "POST", path: "v1/traces/export/test",
            body: Optional<Empty>.none, as: TestExport.self
        ).data
    }

    func removeTraceExport() async throws {
        struct Empty: Encodable, Sendable {}
        struct Ack: Decodable, Sendable {
            struct D: Decodable, Sendable { var removed: Bool }
            var data: D
        }
        _ = try await mutate(
            "DELETE", path: "v1/traces/export",
            body: Optional<Empty>.none, as: Ack.self
        )
    }

    /// One collector on the Traces shelf, as the gateway stores it.
    struct TraceSink: Codable, Sendable, Identifiable, Equatable {
        var id: String
        var name: String
        var endpoint: String
        var project: String?
        var enabled: Bool?
        var service: String?
        var cards: [String]?
        var hasKey: Bool?

        enum CodingKeys: String, CodingKey {
            case id, name, endpoint, project, enabled, service, cards
            case hasKey = "has_key"
        }
    }

    struct SinkList: Decodable, Sendable {
        var data: [TraceSink]
    }

    struct NewSinks: Encodable, Sendable {
        var sinks: [TraceSink]
        var keys: [String: String]

        enum CodingKeys: String, CodingKey { case sinks, keys }
    }

    func traceSinks() async throws -> [TraceSink] {
        try await get("v1/traces/sinks", as: SinkList.self).data
    }

    @discardableResult
    func saveTraceSinks(_ sinks: [TraceSink], keys: [String: String] = [:]) async throws -> [TraceSink] {
        try await mutate(
            "PUT", path: "v1/traces/sinks",
            body: NewSinks(sinks: sinks, keys: keys), as: SinkList.self
        ).data
    }

    /// Sends one synthetic span, so a collector can be proved before a real request depends
    /// on it.
    func testTraceSink(_ id: String) async throws -> TestExport.Payload {
        struct Empty: Encodable, Sendable {}
        let encoded = id.addingPercentEncoding(withAllowedCharacters: .alphanumerics) ?? id
        return try await mutate(
            "POST", path: "v1/traces/sinks/\(encoded)/test",
            body: Optional<Empty>.none, as: TestExport.self
        ).data
    }

    /// Switches one catalogue model on or off for this key. The id carries a slash
    /// (`aws-bedrock/claude-haiku-4-5`), so it has to be percent-encoded into the path
    /// rather than sent as a query — an unescaped slash would read as two path segments.
    func setModel(_ id: String, enabled: Bool) async throws -> ModelToggle {
        struct Empty: Encodable, Sendable {}
        let encoded = id.addingPercentEncoding(withAllowedCharacters: .alphanumerics) ?? id
        return try await mutate(
            "PATCH", path: "v1/models/\(encoded)/\(enabled ? "enable" : "disable")",
            body: Optional<Empty>.none, as: ModelToggle.self
        )
    }

    /// Every model a provider owns, on or off in one request.
    ///
    /// The per-model endpoint would need one round trip per model from a settings row, and
    /// would leave the key half-restricted in between; the gateway applies the whole set in
    /// a single write.
    func setProviderAccess(_ provider: String, enabled: Bool) async throws -> ProviderToggle {
        struct Empty: Encodable, Sendable {}
        let encoded = provider.addingPercentEncoding(withAllowedCharacters: .alphanumerics) ?? provider
        return try await mutate(
            "PATCH", path: "v1/models/provider/\(encoded)/\(enabled ? "enable" : "disable")",
            body: Optional<Empty>.none, as: ProviderToggle.self
        )
    }

    /// Where one card's spans go.
    ///
    /// `endpoint` is the card's own destination when it has one; `effective` says
    /// which destination is actually receiving them right now, because "unset" and
    /// "inherited from the organization" look identical in `endpoint` and mean
    /// different things to someone wondering where their traces went.
    /// One span from the gateway's own log, as `/v1/traces` answers it.
    ///
    /// The log is the only place a request says which connection served it and which card
    /// paid: usage rows carry the model and the tokens, and nothing else. Joining the two by
    /// trace id is what lets the panel print the card someone actually used instead of a
    /// placeholder.
    struct LocalSpan: Decodable, Sendable, Identifiable {
        var traceId: String
        var spanId: String
        var name: String
        var start: String
        var end: String
        var status: Int
        var attrs: Attrs

        var id: String { spanId }

        enum CodingKeys: String, CodingKey {
            case name, start, end, status, attrs
            case traceId = "trace_id"
            case spanId = "span_id"
        }

        struct Attrs: Decodable, Sendable {
            var card: String?
            var cardId: String?
            /// The vendor slug, which is what a provider mark is drawn from.
            var provider: String?
            /// The connection's own name: "Passy", "Opencode Go", "Claude Code".
            var providerName: String?
            /// The connection's id, which is what the limits page groups a row by.
            var providerId: String?
            var requestModel: String?
            var input: Double?
            var output: Double?
            var cacheRead: Double?
            var cacheCreate: Double?
            var errorType: String?

            enum CodingKeys: String, CodingKey {
                case card = "passy.card.name"
                case cardId = "passy.card.id"
                case provider = "gen_ai.provider.name"
                case providerName = "passy.provider.name"
                case providerId = "passy.provider.id"
                case requestModel = "gen_ai.request.model"
                case input = "gen_ai.usage.input_tokens"
                case output = "gen_ai.usage.output_tokens"
                case cacheRead = "gen_ai.usage.cache_read_input_tokens"
                case cacheCreate = "gen_ai.usage.cache_creation_input_tokens"
                case errorType = "error.type"
            }
        }
    }

    func localSpans() async throws -> [LocalSpan] {
        try await get("v1/traces", as: ListPayload<LocalSpan>.self).data
    }

    struct KeyTraces: Decodable, Sendable, Equatable {
        var data: Payload

        struct Payload: Decodable, Sendable, Equatable {
            var endpoint: String?
            var headerName: String?
            var headerSet: Bool
            var effective: String
            var orgEndpoint: String?
            var orgEnabled: Bool?

            enum CodingKeys: String, CodingKey {
                case endpoint, effective
                case headerName = "header_name"
                case headerSet = "header_set"
                case orgEndpoint = "org_endpoint"
                case orgEnabled = "org_enabled"
            }
        }
    }

    func keyTraces(_ id: String) async throws -> KeyTraces.Payload {
        struct Empty: Encodable, Sendable {}
        return try await mutate(
            "GET", path: "v1/keys/\(id)/traces", body: Optional<Empty>.none, as: KeyTraces.self
        ).data
    }

    /// Omitted `headerValue` keeps the stored secret, so changing only the URL does not
    /// require the panel to know a key it can never read back.
    func setKeyTraces(
        _ id: String, endpoint: String, headerName: String?, headerValue: String?
    ) async throws -> KeyTraces.Payload {
        struct Body: Encodable, Sendable {
            var endpoint: String
            var headerName: String?
            var headerValue: String?
        }
        return try await mutate(
            "PUT", path: "v1/keys/\(id)/traces",
            body: Body(endpoint: endpoint, headerName: headerName, headerValue: headerValue),
            as: KeyTraces.self
        ).data
    }

    func clearKeyTraces(_ id: String) async throws -> KeyTraces.Payload {
        struct Empty: Encodable, Sendable {}
        return try await mutate(
            "DELETE", path: "v1/keys/\(id)/traces", body: Optional<Empty>.none, as: KeyTraces.self
        ).data
    }

    struct ProviderToggle: Decodable, Sendable {
        var data: Payload
        struct Payload: Decodable, Sendable {
            var provider: String
            var enabled: Bool
            var models: Int
            var restricted: Bool
        }
    }

    struct ModelToggle: Decodable, Sendable {
        var data: Payload
        struct Payload: Decodable, Sendable {
            var model: String
            var enabled: Bool
            var restricted: Bool
        }
    }

    /// Retires a card or puts it back. One route with the direction in the path, like
    /// enable/disable beside it.
    func setCardArchived(_ id: String, archived: Bool) async throws -> StatusChange {
        struct Empty: Encodable, Sendable {}
        return try await mutate(
            "PATCH", path: "v1/keys/\(id)/\(archived ? "archive" : "restore")",
            body: Optional<Empty>.none, as: StatusChange.self
        )
    }

    func setKey(_ id: String, active: Bool) async throws -> StatusChange {
        struct Empty: Encodable, Sendable {}
        return try await mutate(
            "PATCH", path: "v1/keys/\(id)/\(active ? "enable" : "disable")",
            body: Optional<Empty>.none, as: StatusChange.self
        )
    }

    /// Identity probe — confirms a key before we persist it.
    func probe() async throws {
        struct Health: Decodable { var status: String }
        _ = try await HTTP.get(
            base: base, path: "health", headers: ["Authorization": "Bearer \(key)"],
            as: Health.self
        )
    }
}
