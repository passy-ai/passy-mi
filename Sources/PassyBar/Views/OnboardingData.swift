import AppKit
import Foundation

/// Get started — the introduction flow: the provider catalogue, what is already signed in on
/// this Mac, and the key those providers are reached with.
///
/// The flow is two pages with one model behind them, because they are two halves of one
/// question. Page one lists what Passy can connect and takes the credentials nobody can infer;
/// page two turns what you added into a card that points at it. Both pages read
/// `OnboardingModel`, so a row you add on page one is on page two the moment you press
/// Continue.
///
/// Three things about this file are deliberate:
///
/// - **The tick is the flow's, the connection is not.** `status` is local to one run of the
///   flow; `connections` is the list the rest of the app reads. A port that merges the two
///   opens with stale ticks; a port that keeps only the tick adds nothing you can use.
/// - **Detection is real.** `SignInProbe` reads the credentials the CLIs actually keep in
///   `~/.codex/auth.json`, so a row says `Connect` only when this Mac really is signed in.
///   The prototype hard-coded one machine's addresses; this reads yours.
/// - **Nothing is added by a tap.** A row opens its fields and stays un-added until the facts
///   it needs are there — name and key, or a URL for an endpoint. The only exception is a
///   sign-in, whose credential is already on disk.
@Observable
final class OnboardingModel {
    /// What a row's tick can say. `installing` is only ever a sign-in: the only action with
    /// work behind it that a person waits for.
    enum Stage: Equatable {
        case installing
        case done
    }

    /// What was supplied for a row. Kept because the row's name is the *account's* name, and
    /// a row that is added without one is a row that was never really added.
    struct Detail: Equatable {
        var name: String
        var key: String
    }

    // MARK: Page one

    var query = ""
    /// The row whose form is open. Adding is a fact you supply, not a tap.
    var editing: String?
    var draftName = ""
    var draftKey = ""
    var draftUrl = ""
    /// A custom endpoint's billing is the one thing no catalogue can say.
    var draftKind: BillingKind = .usage
    /// Remembered between openings, so a custom endpoint's form reopens where you left it.
    var customKind: BillingKind?

    private(set) var status: [String: Stage] = [:]
    private(set) var details: [String: Detail] = [:]

    // MARK: Page two

    var cardName = "Default"
    /// Every connected provider starts on: a key that reaches nothing is a dud.
    var picked: Set<String>

    // MARK: The world

    let rows: [ProviderRow]
    /// What is signed in on this machine, by row key.
    let signIns: [String: SignIn]
    /// Every connected account, seeded with the ones Utility and Cards already draw, plus
    /// whatever this run of the flow adds. The gateway's connection list replaces this seed;
    /// `connections` is the property the pages read.
    private(set) var connections: [Connection]
    /// The providers a capture starts with switched off. Kept so re-reading the gateway's
    /// list does not quietly re-accept one the capture asked to see off.
    private let providersOff: Set<String>

    init(
        rows: [ProviderRow] = ProviderRow.all,
        signIns: [String: SignIn] = SignInProbe.detect(),
        connections: [Connection] = Connection.seed,
        query: String = "",
        editing: String? = nil,
        done: Set<String> = [],
        installing: Set<String> = [],
        cardName: String = "Default",
        providersOff: Set<String> = []
    ) {
        self.rows = rows
        self.signIns = signIns
        self.connections = connections
        self.providersOff = providersOff
        self.query = query
        self.editing = editing
        self.cardName = cardName
        self.picked = Set(connections.map(\.key)).subtracting(providersOff)

        // A capture cannot wait 1.1 seconds, and cannot click. Both states a row can be in
        // are settable directly, so the tick and the spinner are photographable at all.
        for key in installing { self.status[key] = .installing }
        for key in done {
            self.status[key] = .done
            if let row = rows.first(where: { $0.key == key }) {
                self.details[key] = Detail(name: row.storedName ?? row.name, key: row.key)
            }
        }

        // An open form has to hold something, or a capture of the fields is a capture of
        // three empty boxes with no way to tell which row opened them.
        if let row = editing.flatMap({ key in rows.first(where: { $0.key == key }) }) {
            self.draftName = row.custom ? "" : row.name
            self.draftKind = self.customKind ?? .usage
        }
    }

    // MARK: The gateway's own connections

    /// Replaces the flow's picture of what is connected with the gateway's.
    ///
    /// The model is built once, from `Connection.seed`, which is empty on a real install. A
    /// person who connects Claude Code and comes back to page two therefore saw a page that
    /// had forgotten it, and — worse — the *previous* run's list is what the card editor was
    /// drawing while the flow's own additions were only in memory. Reading the document back
    /// is what makes "1 active" and the key list true rather than remembered.
    ///
    /// The provider's slug is the row key, so `row(for:)` can find the catalogue entry a
    /// connection belongs to and the brand can be drawn from it.
    func apply(_ providers: [GatewaySettings.Provider]) {
        apply(providers.map {
            LiveConnection(
                id: $0.id, slug: $0.kind, name: $0.name, auth: $0.auth,
                account: $0.account, plan: $0.plan
            )
        })
    }

    /// The same, from the gateway's own provider list.
    ///
    /// This is the route that actually knows a subscription's tier: `/v1/providers` resolves
    /// the plan and the address out of the stored credential and its CLI, while the settings
    /// document keeps only the account -- and on an install imported before that read existed,
    /// not even that. Reading the document therefore printed the catalogue's guess ("Claude
    /// Max") over the plan the person had actually bought.
    func apply(_ rows: [PassyClient.ProviderRow]) {
        apply(rows.map {
            LiveConnection(
                id: $0.id, slug: $0.provider, name: $0.name, auth: $0.auth,
                account: $0.account, plan: $0.plan
            )
        })
    }

    /// What a connection looks like once both routes have been flattened into one shape.
    private struct LiveConnection {
        var id: String
        /// The vendor slug.
        var slug: String
        var name: String
        var auth: String?
        var account: String?
        var plan: String?
    }

    private func apply(_ providers: [LiveConnection]) {
        let live = providers.map { provider in
            let row = rows.first { Self.slug($0) == provider.slug || $0.key == provider.slug }
            let isLogin = provider.auth == "oauth"
            return Connection(
                // The gateway's connection id: it is what a card stores, so it is what page
                // two has to hand on.
                key: provider.id,
                provider: row?.key ?? provider.slug,
                brand: row?.custom == true ? "custom" : (row?.key ?? provider.slug),
                name: provider.name,
                // The gateway's own tier, or the billing shape. Never the catalogue's label:
                // these rows come from the gateway, so the connection's own plan is knowable
                // and "Claude Max" over a Pro plan was the page asserting something it had not
                // read. A plan the gateway cannot name yet says "Subscription", which is true
                // and does not contradict the Connections page.
                plan: provider.plan.flatMap { $0.isEmpty ? nil : $0.capitalized }
                    ?? (isLogin ? "Subscription" : "Per-usage"),
                kind: isLogin ? .subscription : .usage,
                via: isLogin ? .login : .key,
                email: isLogin ? provider.account : nil,
                keyName: isLogin ? nil : provider.name
            )
        }
        connections = live
        // Everything the gateway holds is already added, so page two opens with all of it
        // accepted and none of it a decision to make twice.
        picked = Set(live.map(\.key)).subtracting(providersOff)
        // A row that is connected is not a row to connect again: the circle it wears says so,
        // and its button is a check rather than a second press.
        for connection in live {
            guard let row = rows.first(where: { $0.key == connection.provider }) else { continue }
            if status[row.key] == nil { status[row.key] = .done }
            details[row.key] = Detail(name: connection.name, key: connection.email ?? "")
        }
    }

    /// The catalogue's key for a gateway slug, so a connection can be filed under the row it
    /// came from. Two rows share a slug (a sign-in and a key), and the sign-in is the one a
    /// subscription belongs to.
    static func rowKey(for slug: String) -> String {
        switch slug {
        case "anthropic": "claude"
        case "openai": "codex"
        default: slug
        }
    }

    // MARK: What the flow can see

    /// The search reads a row's name *and* its billing, because "subscription" and
    /// "per-usage" are the words a person arrives with.
    var shown: [ProviderRow] {
        let q = query.trimmingCharacters(in: .whitespaces).lowercased()
        guard !q.isEmpty else { return rows }
        return rows.filter { "\(rowName($0)) \(kindLabel($0))".lowercased().contains(q) }
    }

    var trimmedQuery: String { query.trimmingCharacters(in: .whitespaces) }

    /// The row that can connect anything, kept out of the search: when nothing matches, this
    /// is the one a person still needs.
    var customRow: ProviderRow? { rows.first { $0.custom } }

    /// The name you gave it wins over the catalogue's, once it has one.
    func rowName(_ row: ProviderRow) -> String {
        let mine = details[row.key]?.name.trimmingCharacters(in: .whitespaces) ?? ""
        return mine.isEmpty ? row.name : mine
    }

    /// A row says two things: how it is billed and how it is authorised. They are different
    /// facts, and a subscription that needs a key must not read like one that signs in.
    func kindLabel(_ row: ProviderRow) -> String {
        guard row.kind == .custom else { return row.kind.label }
        return customKind?.label ?? "Custom endpoint"
    }

    func signIn(_ row: ProviderRow) -> SignIn? {
        row.auth == .login ? signIns[row.key] : nil
    }

    /// The accounts this row already has here, added or merely present.
    ///
    /// Two different facts that the page conflated: a login sitting in a CLI on this Mac is
    /// something to connect, while a connection in the document is already done. Both wore
    /// "1 found", so a page whose whole job is to say what is true read as if nothing had
    /// been added yet.
    func added(_ row: ProviderRow) -> [Connection] {
        connections.filter { $0.provider == row.key }
    }

    /// The row's one line: how it is billed, then what is already true of it.
    ///
    /// The count is the point — the Connections page's own wording, in the same order, so the
    /// two pages describe one machine. "found" is a login nobody has connected; "active" is a
    /// connection in the gateway, which is the state that makes a card worth making.
    func stateLabel(_ row: ProviderRow) -> String {
        let billing = kindLabel(row)
        let live = added(row)
        if !live.isEmpty {
            return "\(billing) (\(live.count) active)"
        }
        if signIn(row) != nil {
            return "\(billing) (1 found)"
        }
        return billing
    }

    /// A connection's second line, with any credential masked.
    ///
    /// The address is the one thing a row prints about a sign-in, and a key is never printed
    /// at all: it is masked to its last four characters the way the Cards and Utility pages
    /// mask one. The flow used to hand the whole string to the row, which on a machine with a
    /// real key put a live credential on screen in a list.
    static func line(for connection: Connection) -> String {
        let plan = connection.plan.isEmpty ? "Connected" : connection.plan
        if connection.via == .key {
            let name = connection.keyName ?? ""
            let masked = connection.key.hasPrefix("••••")
                ? connection.key
                : maskedTail(connection.key)
            let parts = [name, masked].filter { !$0.isEmpty }
            return parts.isEmpty ? plan : parts.joined(separator: " ")
        }
        guard let who = connection.email, !who.isEmpty else { return plan }
        return "\(plan) (\(who))"
    }

    /// The last four characters, behind dots: the shape every page uses for a secret.
    static func maskedTail(_ secret: String) -> String {
        let tail = String(secret.suffix(4))
        return tail.isEmpty ? "" : "••••\(tail)"
    }

    func stage(_ row: ProviderRow) -> Stage? { status[row.key] }

    /// Adding is possible the moment the facts are there, and never before.
    func canCommit(_ row: ProviderRow) -> Bool {
        switch row.auth {
        case .login:
            // A sign-in has nothing to fill in: the credential is already the browser's.
            return true
        case .key, .custom:
            return !draftName.trimmingCharacters(in: .whitespaces).isEmpty
                && !draftKey.trimmingCharacters(in: .whitespaces).isEmpty
                && (!row.custom || !draftUrl.trimmingCharacters(in: .whitespaces).isEmpty)
        }
    }

    var anythingAdded: Bool { status.values.contains(.done) }

    // MARK: Opening a row

    func open(_ row: ProviderRow) {
        // A finished row still opens: signing in again adds another account, and a second
        // custom endpoint is the same shape. Only the in-flight state refuses, because there
        // is nothing to type while it resolves.
        guard status[row.key] != .installing else { return }
        if editing == row.key {
            editing = nil
            return
        }
        editing = row.key
        draftName = details[row.key]?.name ?? (row.custom ? "" : row.name)
        draftKey = ""
        draftUrl = ""
        draftKind = customKind ?? .usage
    }

    func close() {
        editing = nil
        draftKey = ""
    }

    // MARK: Adding a row

    /// A row becomes a real connection, so page two — and every page behind it — knows the
    /// account exists. A circle filled by a tap would claim you connected something you never
    /// gave a credential for.
    func commit(_ row: ProviderRow) {
        // `.done` is not a refusal: pressing a finished row and signing in again is how a
        // second account of the same subscription is added.
        guard canCommit(row), status[row.key] != .installing else { return }
        let signIn = self.signIn(row)
        let billed: BillingKind = row.kind == .custom ? draftKind : row.kind
        // What the rest of the app calls this account. A sign-in's catalogue label names the
        // thing you connect ("Codex"); the account's name is the short one.
        let name = row.storedName ?? (trimmed(draftName).isEmpty ? row.name : trimmed(draftName))

        // A key that is already taken means this row has been added before: a second account
        // of the same subscription, or a second custom endpoint. The provider stays the same,
        // the account gets its own key.
        var accountKey = row.key
        var n = 2
        while connections.contains(where: { $0.key == accountKey }) {
            accountKey = "\(row.key)#\(n)"
            n += 1
        }

        connections.append(
            Connection(
                key: accountKey,
                provider: row.key,
                brand: row.custom ? "custom" : row.key,
                name: name,
                // Detected from the credential first: the catalogue's label is a guess about
                // what you might have bought, the login token knows what you did.
                plan: signIn?.plan ?? row.plan ?? billed.label,
                kind: billed,
                via: row.auth == .login ? .login : .key,
                email: row.auth == .login ? signIn?.account : nil,
                keyName: row.auth == .login ? nil : trimmed(draftName)
            )
        )

        details[row.key] = Detail(name: name, key: signIn?.account ?? "")
        status[row.key] = row.installable ? .installing : .done
        if row.custom { customKind = draftKind }

        if row.installable {
            // Long enough to read as work, short enough that nobody thinks it hung. Not
            // cancelled when the flow closes: the work finishes while you look elsewhere, and
            // the shell outlives this screen.
            Task { @MainActor in
                try? await Task.sleep(nanoseconds: 1_100_000_000)
                if status[row.key] == .installing { status[row.key] = .done }
            }
        }

        editing = nil
        draftKey = ""
    }

    // MARK: Page two

    var canCreate: Bool {
        !trimmed(cardName).isEmpty && !picked.isEmpty
    }

    /// The card, minted the way the app mints every card today: the id is a clock, the key is
    /// `me_` + 32 hex. `CardsModel.add` is where the gateway's own create call takes over.
    func makeCard() -> CardRecord? {
        guard canCreate else { return nil }
        return CardRecord(
            id: "c\(Int(Date().timeIntervalSince1970 * 1000))",
            name: trimmed(cardName),
            key: CardsModel.newKey(),
            // Kept in the order the accounts are listed, not the order they were toggled, so
            // a card reads the same way twice.
            // The providers, not the accounts: two Codex logins are one provider on the card,
            // and listing it twice would print the same mark twice.
            //
            // The *slug*, not the row's key. A row is called "claude" in this flow and
            // "anthropic" in the gateway, and a card stores connection ids resolved from the
            // slug -- so handing over the row's own name matched nothing and minted a card
            // that reached no provider.
            providers: Array(Set(
                connections
                    .filter { picked.contains($0.key) }
                    .map { Self.slug(for: $0.provider) }
            )).sorted(),
            traces: []
        )
    }

    /// Every connected account starts accepted: a card with one provider off is a card
    /// someone has to work out before it can be saved. Called when page two appears, because
    /// an account connected a second ago was not in the list this model was built from.
    func pickAll() {
        picked = Set(connections.map(\.key))
    }

    /// The gateway's slug for a row. Two rows are the same vendor seen twice (a sign-in and a
    /// key), so they share one slug.
    static func slug(_ row: ProviderRow) -> String {
        slug(for: row.key)
    }

    /// The same mapping, for a connection that remembers only its row's key. `apply` files a
    /// connection under the catalogue row it came from, and the card needs the vendor.
    static func slug(for rowKey: String) -> String {
        // The catalogue's key is a row's name; the gateway's slug is the vendor's own. These are
        // the ones that differ, and every mismatch read as "unknown subscription provider" on a
        // row that works: GitHub Copilot sent `githubcopilot` to a gateway that knows `copilot`.
        switch rowKey {
        case "claude", "anthropic-api": "anthropic"
        case "codex", "openai-api": "openai"
        case "githubcopilot": "copilot"
        case "kimi": "moonshot"
        case "glm": "zai"
        case "googlegemini": "google"
        case "mistralai": "mistral"
        case "opencode": "opencode-zen"
        case "grok": "xai"
        default: rowKey
        }
    }

    /// The write, where it can run without a view: one press, one connection. A sign-in
    /// imports the login this Mac already has, or starts the CLI's own browser sign-in when
    /// it has none; a key is written to the keychain with the provider that uses it. Returns
    /// the gateway's own sentence on failure.
    func connect(_ row: ProviderRow, api: PassyClient?) async -> String? {
        guard let api else { return "The gateway is not running yet." }
        let name = draftName.trimmingCharacters(in: .whitespaces)
        do {
            if row.auth == .login {
                // A sign-in is not a connection until the browser says so. The row used to go
                // green the moment the gateway handed back a consent URL, which is a claim
                // about a page nobody had opened yet: the flow then listed an account the
                // gateway did not have, and the panel later said it needed a key.
                switch try await api.beginLogin(provider: Self.slug(row)) {
                case .imported:
                    commit(row)
                    return nil
                case let .browser(start):
                    if let link = URL(string: start.authorizeURL) {
                        NSWorkspace.shared.open(link)
                    }
                    // The tab is the user's to finish. Watch it for a few minutes rather than
                    // forever: a flow that never gives up cannot be used again without a quit.
                    for _ in 0..<150 {
                        try? await Task.sleep(nanoseconds: 2_000_000_000)
                        let answer = try await api.pollBrowserSignIn(session: start.session)
                        switch answer.status {
                        case "done":
                            commit(row)
                            return nil
                        case "error", "cancelled":
                            return answer.message ?? "That sign-in did not finish."
                        default:
                            continue
                        }
                    }
                    return "The sign-in is still waiting in your browser."
                case let .device(start):
                    // The code is the whole sign-in: put it where the person can paste it, open
                    // the vendor's page, and watch the session the gateway is holding.
                    NSPasteboard.general.clearContents()
                    NSPasteboard.general.setString(start.userCode, forType: .string)
                    if let link = URL(string: start.verifyURL) { NSWorkspace.shared.open(link) }
                    for _ in 0..<taskTime(start) {
                        try? await Task.sleep(nanoseconds: UInt64(max(start.interval, 2)) * 1_000_000_000)
                        let answer = try await api.pollDeviceSignIn(session: start.session)
                        switch answer.status {
                        case "done":
                            commit(row)
                            return nil
                        case "error", "cancelled":
                            return answer.message ?? "That sign-in did not finish."
                        default:
                            continue
                        }
                    }
                    return "The code \(start.userCode) is on your clipboard and at \(start.verifyURL)."
                }
            } else {
                _ = try await api.addProvider(
                    PassyClient.NewProvider(
                        provider: Self.slug(row),
                        token: draftKey.trimmingCharacters(in: .whitespacesAndNewlines),
                        name: name.isEmpty ? nil : name,
                        baseUrl: row.custom ? draftUrl.trimmingCharacters(in: .whitespaces) : nil,
                        kind: nil
                    )
                )
            }
            commit(row)
            return nil
        } catch {
            return (error as? LocalizedError)?.errorDescription ?? "The gateway refused that."
        }
    }

    func toggle(_ connection: Connection, on: Bool) {
        if on {
            picked.insert(connection.key)
        } else {
            picked.remove(connection.key)
        }
    }

    /// How many polls a code is worth: its own lifetime, in its own interval, with a floor so a
    /// provider that says "every 0 seconds" cannot spin.
    private func taskTime(_ start: PassyClient.DeviceSignIn) -> Int {
        let interval = max(start.interval, 2)
        return max(1, start.expiresIn / interval)
    }

    private func trimmed(_ text: String) -> String {
        text.trimmingCharacters(in: .whitespacesAndNewlines)
    }
}

// MARK: - The catalogue

/// How a provider is sold. Three values, because a custom endpoint is neither until you say.
enum BillingKind: String, Equatable {
    case subscription
    case usage
    case custom

    var label: String {
        switch self {
        case .subscription: "Subscription"
        case .usage: "Per-usage"
        case .custom: "Custom endpoint"
        }
    }
}

/// How a row is authorised: on the provider's site, or with a key you paste.
enum ProviderAuth: Equatable {
    case login
    case key
    case custom
}

struct ProviderRow: Identifiable, Equatable {
    let key: String
    let name: String
    let kind: BillingKind
    let auth: ProviderAuth
    /// Installed by Passy, so the row's action is a button rather than a row tap.
    var installable = false
    /// The row for an endpoint nobody listed: it discloses fields, not a tap.
    var custom = false
    /// What the rest of the app calls this account once it is added — the picker's own
    /// label ("Claude Max / Pro") is a menu entry, not an account.
    var storedName: String?
    var plan: String?

    var id: String { key }

    /// The provider list itself, not an agent list: everything Passy can connect, in the
    /// order a person recognises it, with the three native sign-ins first because the first
    /// thing a new machine needs is the thing itself.
    static let all: [ProviderRow] = [
        // the three native subscription sign-ins
        ProviderRow(
            key: "claude", name: "Claude Code", kind: .subscription, auth: .login,
            installable: true, storedName: "Claude", plan: "Claude Max"
        ),
        ProviderRow(
            key: "codex", name: "Codex", kind: .subscription, auth: .login,
            installable: true, storedName: "Codex", plan: "Pro"
        ),
        ProviderRow(
            key: "githubcopilot", name: "GitHub Copilot", kind: .subscription, auth: .login,
            installable: true, storedName: "Copilot", plan: "Copilot Pro"
        ),
        // Devin signs in on its own page, which shows a code to paste back rather than
        // redirecting to a port, so it is a login here and not a key.
        ProviderRow(
            key: "devin", name: "Devin", kind: .subscription, auth: .login,
            storedName: "Devin", plan: "Devin"
        ),
        // Our own gateway, and the one row that needs nothing else installed. It sits directly
        // under the sign-ins because it is the shortest path from a fresh machine to a request.
        ProviderRow(key: "passy", name: "Passy", kind: .usage, auth: .key),
        // subscription plans that issue a key instead of a browser session
        ProviderRow(key: "glm", name: "GLM Coding Plan", kind: .subscription, auth: .key),
        ProviderRow(key: "kimi", name: "Kimi Coding Plan", kind: .subscription, auth: .key),
        ProviderRow(key: "qwen", name: "Qwen Token Plan", kind: .subscription, auth: .key),
        ProviderRow(key: "xiaomi", name: "Xiaomi MiMo Token Plan", kind: .subscription, auth: .key),
        // Limits-only plans: their token reads the plan and there is no address to route a
        // completion to, which is why they were missing from a first run that only offered
        // things a card could spend. Reading what a plan is worth is the whole point of the page.
        ProviderRow(key: "kiro", name: "Kiro", kind: .subscription, auth: .key),
        ProviderRow(key: "minimax", name: "MiniMax", kind: .subscription, auth: .key),
        // the two first-party APIs on a key: the same companies as the sign-ins above, but
        // billed per token, which is a different row and a different decision
        ProviderRow(key: "openai-api", name: "OpenAI API", kind: .usage, auth: .key),
        ProviderRow(key: "anthropic-api", name: "Claude API", kind: .usage, auth: .key),
        // a subscription token, not a sign-in: the plan issues a key
        ProviderRow(key: "commandcode", name: "Command Code", kind: .subscription, auth: .key),
        // per-token endpoints, including the two the proxy reaches by key or preset
        ProviderRow(key: "googlegemini", name: "Google Gemini", kind: .usage, auth: .key),
        // A service account JSON rather than an API key. The gateway mints a bearer from it, so
        // the row asks for the file and nothing else.
        ProviderRow(key: "vertex", name: "Vertex", kind: .usage, auth: .key),
        ProviderRow(key: "grok", name: "Grok", kind: .usage, auth: .key),
        ProviderRow(key: "openrouter", name: "OpenRouter", kind: .usage, auth: .key),
        ProviderRow(key: "deepseek", name: "DeepSeek", kind: .usage, auth: .key),
        ProviderRow(key: "groq", name: "Groq", kind: .usage, auth: .key),
        ProviderRow(key: "nvidia", name: "NVIDIA", kind: .usage, auth: .key),
        ProviderRow(key: "meta", name: "Meta", kind: .usage, auth: .key),
        ProviderRow(key: "mistralai", name: "Mistral", kind: .usage, auth: .key),
        ProviderRow(key: "opencode", name: "OpenCode Zen", kind: .usage, auth: .key),
        // the one row that is ours rather than another company's
        ProviderRow(key: "custom", name: "Custom provider", kind: .custom, auth: .custom, custom: true),
    ]
}

// MARK: - What is signed in on this machine

/// A login the CLI already made, and the file that proves it.
struct SignIn: Equatable {
    var account: String
    var plan: String?
    /// Shown as the path a person would recognise, with the home directory abbreviated.
    var from: String
}

/// Reads the credentials the CLIs keep, so a sign-in row can say what is already true instead
/// of asking for it twice.
///
/// Only rows whose credential is a file on this machine can be answered this way. Copilot is
/// deliberately absent: it signs in through the `gh` CLI, and a machine without it is the case
/// the fallback exists for.
enum SignInProbe {
    static func detect() -> [String: SignIn] {
        var found: [String: SignIn] = [:]
        if let codex = codex() { found["codex"] = codex }
        if let claude = claude() { found["claude"] = claude }
        return found
    }

    /// `~/.codex/auth.json` carries the login token; its id token is a JWT whose payload names
    /// the account and the plan.
    private static func codex() -> SignIn? {
        guard let data = try? Data(contentsOf: home(".codex/auth.json")),
              let root = try? JSONSerialization.jsonObject(with: data) as? [String: Any]
        else { return nil }
        guard let tokens = root["tokens"] as? [String: Any] else { return nil }

        var account = ""
        var plan: String?
        if let idToken = tokens["id_token"] as? String,
           let claims = jwtPayload(idToken) {
            if let email = claims["email"] as? String { account = email }
            if let auth = claims["https://api.openai.com/auth"] as? [String: Any],
               let raw = auth["chatgpt_plan_type"] as? String {
                plan = raw.prefix(1).uppercased() + raw.dropFirst()
            }
        }
        // No address and no plan means the file exists but says nothing a row could print.
        guard !account.isEmpty || plan != nil else { return nil }
        return SignIn(account: account.isEmpty ? "this Mac" : account, plan: plan, from: "~/.codex/auth.json")
    }

    /// Claude Code keeps its login in the login **Keychain**, not in
    /// `~/.claude/.credentials.json`: that file only exists when `CLAUDE_CONFIG_DIR` names a
    /// directory. Reading only the file was the reason a signed-in Mac reported no Claude
    /// Code at all and the row offered a Log in nobody needed.
    ///
    /// Two reads, because the two facts live in different places: the Keychain item
    /// ("Claude Code-credentials") holds the token and the plan tier, and `~/.claude.json`
    /// holds `oauthAccount.emailAddress`. Neither is a secret in the sense that matters here
    /// — a plan name and an address are what the row prints — and neither is logged.
    private static func claude() -> SignIn? {
        var plan: String?
        var from = "~/.claude.json"

        if let data = keychain("Claude Code-credentials"),
           let root = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
           let oauth = root["claudeAiOauth"] as? [String: Any] {
            if let raw = oauth["subscriptionType"] as? String, !raw.isEmpty {
                plan = raw.prefix(1).uppercased() + raw.dropFirst()
            }
            from = "login Keychain"
        }

        var account = ""
        if let data = try? Data(contentsOf: home(".claude.json")),
           let root = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
           let oauth = root["oauthAccount"] as? [String: Any],
           let email = oauth["emailAddress"] as? String {
            account = email
        }

        // Only a real answer counts. The row's whole job is to say what is already true, and
        // a "this Mac" made of nothing is the placeholder this probe exists to replace.
        guard plan != nil || !account.isEmpty else { return nil }
        return SignIn(account: account.isEmpty ? "this Mac" : account, plan: plan, from: from)
    }

    /// One generic-password item from the login Keychain, via `security`.
    ///
    /// The command-line tool rather than Security.framework on purpose: an item's access list
    /// is written when it is created, and a binary whose signature changes on every build
    /// cannot be added to that list without a dialog. `security` is an identity the item
    /// already trusts, so the read answers with no prompt and cannot hang the probe.
    private static func keychain(_ service: String) -> Data? {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/security")
        process.arguments = ["find-generic-password", "-s", service, "-w"]
        let pipe = Pipe()
        process.standardOutput = pipe
        // A missing item writes to stderr and exits non-zero; that is "not signed in", not a
        // failure worth surfacing.
        process.standardError = Pipe()
        do { try process.run() } catch { return nil }
        let data = pipe.fileHandleForReading.readDataToEndOfFile()
        process.waitUntilExit()
        guard process.terminationStatus == 0, !data.isEmpty else { return nil }
        // `security -w` prints the value hex-encoded when it cannot express it as text, which
        // a value holding a newline is. decoded here rather than failing JSON parsing later.
        if let text = String(data: data, encoding: .utf8) {
            let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
            if trimmed.count % 2 == 0, trimmed.hasPrefix("7b"),
               let decoded = Data(hexString: trimmed),
               let first = String(data: decoded, encoding: .utf8)?.trimmingCharacters(
                   in: .whitespacesAndNewlines).first, first == "{" {
                return decoded
            }
            return Data(trimmed.utf8)
        }
        return data
    }

    /// The middle segment of a JWT, decoded. No signature check: this is a file the same user
    /// can already read, and the question is what it says, not whether it was forged.
    private static func jwtPayload(_ token: String) -> [String: Any]? {
        let parts = token.split(separator: ".")
        guard parts.count > 1 else { return nil }
        var base64 = String(parts[1])
            .replacingOccurrences(of: "-", with: "+")
            .replacingOccurrences(of: "_", with: "/")
        while base64.count % 4 != 0 { base64 += "=" }
        guard let data = Data(base64Encoded: base64),
              let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any]
        else { return nil }
        return object
    }

    private static func home(_ path: String) -> URL {
        FileManager.default.homeDirectoryForCurrentUser.appending(path: path)
    }
}

private extension Data {
    /// Bytes from a run of hex digits, or nil when the string is not one.
    ///
    /// `security -w` prints hex when the stored value cannot be shown as text, and reading
    /// that as a string yields JSON that starts with `7b`. Decoding it here keeps the caller's
    /// job to "parse the item", not "parse the item or its transport encoding".
    init?(hexString: String) {
        let digits = Array(hexString.utf8)
        guard digits.count % 2 == 0 else { return nil }
        var bytes = [UInt8]()
        bytes.reserveCapacity(digits.count / 2)
        var index = 0
        while index < digits.count {
            guard let high = Data.nibble(digits[index]),
                  let low = Data.nibble(digits[index + 1]) else { return nil }
            bytes.append(high << 4 | low)
            index += 2
        }
        self = Data(bytes)
    }

    private static func nibble(_ ascii: UInt8) -> UInt8? {
        switch ascii {
        case UInt8(ascii: "0")...UInt8(ascii: "9"): return ascii - UInt8(ascii: "0")
        case UInt8(ascii: "a")...UInt8(ascii: "f"): return ascii - UInt8(ascii: "a") + 10
        case UInt8(ascii: "A")...UInt8(ascii: "F"): return ascii - UInt8(ascii: "A") + 10
        default: return nil
        }
    }
}

// MARK: - A connected account

/// One account Passy can reach, which is what a card points at.
///
/// A card's `providers` hold these **keys**, and the brand is resolved separately for the
/// mark: the same array once meant two things, and one unknown value took a whole page down.
struct Connection: Identifiable, Equatable {
    enum Via: Equatable {
        case login
        case key
    }

    /// The account's own key. Two Codex accounts are two connections, so this cannot be the
    /// provider's name: the name goes in `provider`, which is what a card lists.
    var key: String
    /// The provider this account spends, as the card names it.
    var provider: String
    /// The provider type, for the mark. A custom endpoint has no vendor, so it wears the
    /// app's own tile.
    var brand: String
    var name: String
    var plan: String
    var kind: BillingKind
    var via: Via
    var email: String?
    var keyName: String?

    var id: String { key }

    init(
        key: String,
        provider: String? = nil,
        brand: String,
        name: String,
        plan: String,
        kind: BillingKind,
        via: Via,
        email: String? = nil,
        keyName: String? = nil
    ) {
        self.key = key
        self.provider = provider ?? key
        self.brand = brand
        self.name = name
        self.plan = plan
        self.kind = kind
        self.via = via
        self.email = email
        self.keyName = keyName
    }

    /// The line under the name: plan and address for a subscription, the key's own name for a
    /// pasted credential.
    func accountLabel(_ fallback: String = "Connected") -> String {
        // A pasted credential's line is the name you gave the key: there is no plan to
        // qualify, and printing the same string twice reads as a bug.
        if via == .key, let keyName, !keyName.isEmpty {
            // The row already prints the name; a second line that starts with the same word
            // is the name twice, which is what "Passy" over "Passy ••••5654" was.
            if keyName.hasPrefix(name) {
                let rest = keyName.dropFirst(name.count).trimmingCharacters(in: .whitespaces)
                if !rest.isEmpty { return rest }
            }
            return keyName
        }
        let plan = plan.isEmpty ? fallback : plan
        guard let who = email, !who.isEmpty else { return plan }
        return "\(plan) (\(who))"
    }

    /// What the accounts page already lists: the four this app's install has, so page two is
    /// about the same accounts Utility's rows are.
    static var seed: [Connection] { guard Sample.enabled else { return [] } ; return [
        Connection(
            key: "claude", brand: "claude", name: "Claude", plan: "Max", kind: .subscription,
            via: .login, email: "you@example.com", keyName: nil
        ),
        Connection(
            key: "codex", brand: "codex", name: "Codex", plan: "Pro", kind: .subscription,
            via: .login, email: "you@example.com", keyName: nil
        ),
        Connection(
            key: "commandcode", brand: "commandcode", name: "Command Code", plan: "Pro",
            kind: .subscription, via: .login, email: "you@example.com", keyName: nil
        ),
        Connection(
            key: "openrouter", brand: "openrouter", name: "OpenRouter", plan: "Passy Mi CLI",
            kind: .usage, via: .key, email: nil, keyName: "Passy Mi CLI"
        ),
    ] }
}
