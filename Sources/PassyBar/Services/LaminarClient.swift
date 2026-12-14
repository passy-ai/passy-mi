import Foundation

/// Reads a trace's spans back from Laminar, so a row in Recent requests can show the
/// structure behind it — the agent's own child spans, tools, and per-call tokens.
///
/// Laminar has no "get trace" REST resource; the dashboard's trace view is server-side
/// SQL. What it *does* expose to any project key is `POST /v1/sql/query` against the
/// same ClickHouse tables the dashboard reads, so that is the endpoint used here. The
/// query is the same one Laminar's own trace view issues, narrowed to the columns this
/// panel draws.
///
/// Two things about the key are worth knowing, because both fail quietly:
/// **ingest-only keys cannot read** (Laminar answers a blank 404, the same as a missing
/// resource), and the read API lives on the OTLP host, not the dashboard host — the
/// dashboard sits behind basic auth, which would collide with the `Authorization`
/// header a bearer key needs.
enum Laminar {
    /// Same host the spans are exported to: it serves the whole `/v1` API, not just
    /// `/v1/traces`, and it authenticates with the project key alone.
    static let defaultBaseURL = URL(string: "https://otlp.abslm.nl")!

    struct Config: Sendable {
        var baseURL: URL
        var apiKey: String
    }

    enum Failure: LocalizedError {
        case noKey
        case badURL
        case transport
        /// Refused. Carries *where* and *which key*, because "the key" is ambiguous the
        /// moment a user has more than one — the app shows a four-character tail on the
        /// card page for exactly this reason.
        case unauthorized(host: String, keyTail: String)
        case notFound
        case http(Int, String)

        var errorDescription: String? {
            switch self {
            case .noKey: "No Laminar key saved. Add one in Setup to read traces."
            case .badURL: "That Laminar URL isn't valid."
            case .transport: "Couldn't reach Laminar."
            case let .unauthorized(host, keyTail):
                "Laminar at \(host) refused the key ending \(keyTail)."
            case .notFound: "Laminar has no spans for this trace. An ingest-only key answers the same way, so use a project key."
            case let .http(code, body):
                body.isEmpty ? "Laminar returned \(code)." : "Laminar returned \(code): \(body)"
            }
        }
    }

    // MARK: Spans

    /// One span, reduced to what the panel draws. Tokens and cost are already
    /// aggregated by Laminar over that span's children.
    struct Span: Identifiable, Sendable {
        var spanId: String
        var parentSpanId: String?
        var name: String
        var kind: Kind
        var model: String?
        /// The card (virtual key) the request was made with. Only the gateway knows it, so
        /// it arrives as a span attribute and is empty for spans from other clients.
        var agent: String?
        /// `success`, `error`, or empty when the exporter did not say.
        var status: String?
        var inputTokens: Int
        var outputTokens: Int
        var cost: Double
        var start: Date
        var end: Date

        var id: String { spanId }
        var duration: TimeInterval { max(end.timeIntervalSince(start), 0) }
        var hasUsage: Bool { inputTokens > 0 || outputTokens > 0 || cost > 0 }
    }

    /// Laminar stores the type as a `u8`; the strings only exist in its UI.
    enum Kind: String, Sendable {
        case llm, tool, pipeline, executor, evaluator, evaluation, humanEvaluator, cached, other

        init(code: Int) {
            switch code {
            case 1: self = .llm
            case 2: self = .pipeline
            case 3: self = .executor
            case 4: self = .evaluator
            case 5: self = .evaluation
            case 6: self = .tool
            case 7: self = .humanEvaluator
            case 8: self = .cached
            default: self = .other
            }
        }
    }

    /// A span plus its place in the tree. The list is pre-order, so indentation alone
    /// expresses the nesting and the view stays a flat `ForEach`.
    struct Node: Identifiable, Sendable {
        var span: Span
        var depth: Int
        var id: String { span.spanId }
    }

    // MARK: Fetch

    /// The columns Laminar's own trace view selects, minus the ones this panel does not
    /// draw. `formatDateTime` with an explicit format is what their frontend uses; the
    /// raw column is nanoseconds and does not round-trip through JSON as a date.
    private static let query = """
        SELECT
          span_id AS spanId,
          parent_span_id AS parentSpanId,
          name AS name,
          span_type AS spanType,
          input_tokens AS inputTokens,
          output_tokens AS outputTokens,
          total_cost AS totalCost,
          formatDateTime(start_time, '%Y-%m-%dT%H:%i:%S.%fZ') AS startTime,
          formatDateTime(end_time, '%Y-%m-%dT%H:%i:%S.%fZ') AS endTime,
          model AS model,
          status AS status,
          coalesce(
            nullIf(JSONExtractString(attributes, 'passy.card.name'), ''),
            JSONExtractString(attributes, 'gen_ai.agent.name')
          ) AS agent
        FROM spans
        WHERE trace_id = {traceId: UUID}
        ORDER BY start_time ASC
        LIMIT 500
        """

    static func spans(traceId: String, config: Config) async throws -> [Span] {
        guard !config.apiKey.isEmpty else { throw Failure.noKey }
        if traceId.isEmpty { return [] }

        let body = SQLRequest(query: query, parameters: ["traceId": canonicalUUID(traceId)])
        let response: SQLResponse
        do {
            response = try await HTTP.send(
                "POST",
                base: config.baseURL,
                path: "v1/sql/query",
                body: body,
                headers: ["Authorization": "Bearer \(config.apiKey)"],
                as: SQLResponse.self
            )
        } catch is URLError {
            // `HTTP.send` lets transport errors through as `URLError`; without this
            // the panel showed URLSession's own sentence ("Could not connect to the
            // server") to someone who wanted to know about Laminar.
            throw Failure.transport
        } catch let failure as HTTP.Failure {
            switch failure {
            case .unauthorized:
                throw Failure.unauthorized(
                    host: config.baseURL.host ?? config.baseURL.absoluteString,
                    keyTail: String(config.apiKey.suffix(4))
                )
            case .badURL: throw Failure.badURL
            case .transport: throw Failure.transport
            case let .http(code, text):
                // Laminar answers 404 rather than 403 for a key that may not read.
                if code == 404 { throw Failure.notFound }
                throw Failure.http(code, text)
            }
        }

        return response.data.compactMap { row in
            guard let start = parseDate(row.startTime?.value), let end = parseDate(row.endTime?.value) else {
                return nil
            }
            return Span(
                spanId: row.spanId.value ?? "",
                parentSpanId: row.parentSpanId?.value,
                name: row.name?.value ?? "(unnamed)",
                kind: Kind(code: row.spanType?.int ?? 0),
                model: row.model?.value,
                agent: row.agent?.value.flatMap { $0.isEmpty ? nil : $0 },
                status: row.status?.value.flatMap { $0.isEmpty ? nil : $0 },
                inputTokens: row.inputTokens?.int ?? 0,
                outputTokens: row.outputTokens?.int ?? 0,
                cost: row.totalCost?.double ?? 0,
                start: start,
                end: end
            )
        }
    }

    /// The gateway writes 32 hex characters (the OTLP spelling, no dashes); Laminar's
    /// ClickHouse column is a `UUID`, and its parameter parser rejects the undashed
    /// form. Without this the query fails for every trace — the vocabulary of the
    /// export side and the read side disagree by two characters.
    static func canonicalUUID(_ raw: String) -> String {
        let hex = raw.lowercased().replacingOccurrences(of: "-", with: "")
        guard hex.count == 32, hex.allSatisfy(\.isHexDigit) else { return raw }
        let a = hex.prefix(8)
        let b = hex.dropFirst(8).prefix(4)
        let c = hex.dropFirst(12).prefix(4)
        let d = hex.dropFirst(16).prefix(4)
        let e = hex.dropFirst(20)
        return "\(a)-\(b)-\(c)-\(d)-\(e)"
    }

    /// Pre-order walk. Roots are the spans whose parent is the nil UUID (Laminar's
    /// spelling of "no parent") or whose parent is not in the result; anything left
    /// after the walk — a malformed cycle — is appended at depth 0 rather than dropped,
    /// because a span that silently disappears is worse than one at the wrong indent.
    static func tree(_ spans: [Span]) -> [Node] {
        let nilUUID = "00000000-0000-0000-0000-000000000000"
        let known = Set(spans.map(\.spanId))
        var children: [String: [Span]] = [:]
        var roots: [Span] = []

        for span in spans {
            if let parent = span.parentSpanId, parent != nilUUID, known.contains(parent) {
                children[parent, default: []].append(span)
            } else {
                roots.append(span)
            }
        }

        var out: [Node] = []
        var placed = Set<String>()

        func walk(_ span: Span, _ depth: Int) {
            guard !placed.contains(span.spanId), depth < 12 else { return }
            placed.insert(span.spanId)
            out.append(Node(span: span, depth: depth))
            for child in children[span.spanId] ?? [] {
                walk(child, depth + 1)
            }
        }

        for root in roots.sorted(by: { $0.start < $1.start }) { walk(root, 0) }
        for span in spans.sorted(by: { $0.start < $1.start }) where !placed.contains(span.spanId) {
            walk(span, 0)
        }
        return out
    }

    // MARK: Dates

    /// `%f` is six fractional digits; three- and zero-digit variants occur in older
    /// rows, so all three formats are tried before giving up on the span.
    private static let dateFormats = [
        "yyyy-MM-dd'T'HH:mm:ss.SSSSSS'Z'",
        "yyyy-MM-dd'T'HH:mm:ss.SSS'Z'",
        "yyyy-MM-dd'T'HH:mm:ss'Z'",
    ]

    private static let formatters: [DateFormatter] = dateFormats.map { format in
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.timeZone = TimeZone(identifier: "UTC")
        formatter.dateFormat = format
        return formatter
    }

    private static func parseDate(_ text: String?) -> Date? {
        guard let text, !text.isEmpty else { return nil }
        for formatter in formatters {
            if let date = formatter.date(from: text) { return date }
        }
        return nil
    }

    // MARK: Wire types

    private struct SQLRequest: Encodable, Sendable {
        var query: String
        var parameters: [String: String]
    }

    private struct SQLResponse: Decodable, Sendable {
        var data: [Row]
    }

    private struct Row: Decodable, Sendable {
        var spanId: Textish
        var parentSpanId: Textish?
        var name: Textish?
        var spanType: Numberish?
        var inputTokens: Numberish?
        var outputTokens: Numberish?
        var totalCost: Numberish?
        var startTime: Textish?
        var endTime: Textish?
        var model: Textish?
        var status: Textish?
        var agent: Textish?
    }

    /// ClickHouse values arrive as JSON numbers *or* strings depending on the column
    /// type and the server's settings — `UInt64` above 2^53 has to be a string — so
    /// every numeric field tolerates both rather than failing the whole trace.
    private struct Numberish: Decodable, Sendable {
        var int = 0
        var double: Double = 0

        init(from decoder: Decoder) throws {
            let container = try decoder.singleValueContainer()
            if let value = try? container.decode(Int.self) {
                int = value
                double = Double(value)
            } else if let value = try? container.decode(Double.self) {
                double = value
                int = Int(value)
            } else if let text = try? container.decode(String.self), let value = Double(text) {
                double = value
                int = Int(value)
            }
        }
    }

    private struct Textish: Decodable, Sendable {
        var value: String?

        init(from decoder: Decoder) throws {
            let container = try decoder.singleValueContainer()
            if let text = try? container.decode(String.self) {
                value = text
            } else if let number = try? container.decode(Int.self) {
                value = String(number)
            } else if let number = try? container.decode(Double.self) {
                value = String(number)
            }
        }
    }
}
