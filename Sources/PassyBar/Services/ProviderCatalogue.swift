import Foundation

/// The providers the panel offers, grouped the way they are paid for.
///
/// Passy supports two funding models that are *not* interchangeable in a user's head:
/// a **subscription** (a plan you already have, like Claude Max or a coding plan) and
/// **usage** (an API key billed per token). The gateway stores both as one
/// bearer token, but "which of these do I already own" is the question this tab
/// answers, and a single flat list of connections answers it badly.
///
/// This list is curated, not exhaustive. It holds the providers someone is likely to
/// connect here; everything else is reachable through the custom row, and a connection
/// to a provider that is *not* in this list still appears under its own heading rather
/// than disappearing — see `entries(for:connected:)`.
enum ProviderCatalogue {
    enum Group: String, CaseIterable, Identifiable {
        case subscription
        case usage

        var id: String { rawValue }

        var title: String {
            switch self {
            case .subscription: "Subscriptions"
            case .usage: "Usage-based"
            }
        }
    }

    struct Entry: Identifiable {
        /// The provider slug the API stores. "custom" is not a provider: it opens the
        /// free-form form instead of a known one.
        var id: String
        var name: String
        var group: Group
        /// Passed to `ModelLogoView` as the model, so "zai" can borrow the GLM artwork
        /// and anything without art gets a monogram of its own name.
        var logo: String
        /// Where the user gets the credential. Nil when there is no page worth sending
        /// someone to (a plan you buy in an app, not a key you generate).
        var keyURL: URL?
        /// The second line of the form: what to paste, or why there is nothing to paste.
        var note: String?
        /// How this plan actually authenticates. A subscription is not one flow: three of
        /// them keep a login a CLI already made, and the rest hand you a token to paste.
        var auth: Auth = .key

        /// Token placeholder in the provider's own words, when it has one.
        var tokenPlaceholder: String?

        /// Token field placeholder, in the provider's own words.
        var placeholder: String {
            switch group {
            case .subscription: "Paste the subscription token"
            case .usage: "Paste the API key"
            }
        }
    }

    /// The three ways a provider can be authenticated.
    ///
    /// `login` is the CLI's own OAuth login, which the gateway imports and refreshes.
    /// `token` is a subscription token you copy out of a console — the plan is a
    /// subscription, but there is still something to paste, which is the distinction the
    /// first version of this page missed.
    enum Auth {
        /// A login this app drives itself, in a browser the provider controls.
        case key, token, login, device, browser
    }

    /// Group order is deliberate: subscriptions first, because a plan someone already
    /// pays for is the cheapest thing to route through.
    private static let curated: [Entry] = [
        // MARK: Subscriptions
        //
        // Classified against the manifest repo's `docs/providers/subscription-based-providers.md`
        // and its provider registry: a row belongs here when the thing you buy is a *plan*,
        // whatever the credential that comes out of it looks like. Service URLs are the
        // pages those plans are actually sold or managed on — an API-key console is the
        // wrong destination for a plan, which is what "Grok" pointing at console.x.ai was.
        Entry(
            id: "anthropic", name: "Claude Code", group: .subscription, logo: "claude",
            keyURL: URL(string: "https://claude.ai"),
            note: "Run `claude setup-token`, or use the login Claude Code already has.",
            auth: .login
        ),
        Entry(
            id: "openai", name: "Codex", group: .subscription, logo: "gpt",
            keyURL: URL(string: "https://chatgpt.com/"),
            note: "Uses the login Codex already has; no key to paste.",
            auth: .login
        ),
        Entry(
            // Our own endpoint, fourth in the list because it is the one connection that
            // needs nothing else installed: one key, and it speaks both dialects an agent
            // might send. Not a subscription and not a vendor key — a gateway, which is
            // what this app is.
            id: "passy", name: "Passy", group: .usage, logo: "notch",
            keyURL: URL(string: "https://api.passy.ai"),
            note: "passy_ keys. Speaks Anthropic and OpenAI on the same base URL.",
            auth: .key, tokenPlaceholder: "Paste the passy_ key"
        ),
        Entry(
            id: "copilot", name: "GitHub Copilot", group: .subscription, logo: "GitHub Copilot",
            keyURL: URL(string: "https://github.com/features/copilot"),
            note: "Signs in with your GitHub account, no key to paste.",
            auth: .device
        ),
        Entry(
            id: "gemini", name: "Google AI Pro", group: .subscription, logo: "gemini",
            keyURL: URL(string: "https://ai.google.dev"),
            note: "Uses the login Gemini CLI already has; no key to paste.",
            auth: .login
        ),
        Entry(
            // Google's Cloud Code Assist surface, which is what the Antigravity client
            // itself uses. Not the Gemini API: a plan token is refused there.
            id: "antigravity", name: "Antigravity", group: .subscription, logo: "antigravity",
            keyURL: URL(string: "https://antigravity.google"),
            note: nil,
            auth: .browser
        ),
        Entry(
            id: "xai", name: "Grok", group: .subscription, logo: "grok",
            keyURL: URL(string: "https://x.ai"),
            note: "Signs in with your xAI account, no key to paste.",
            auth: .device
        ),
        Entry(
            id: "zai", name: "GLM Coding Plan", group: .subscription, logo: "glm",
            keyURL: URL(string: "https://z.ai"),
            note: "Paste the Coding Plan token from Z.ai.",
            auth: .token, tokenPlaceholder: "Paste the Coding Plan token"
        ),
        Entry(
            id: "moonshot", name: "Kimi Coding Plan", group: .subscription, logo: "kimi",
            keyURL: URL(string: "https://www.kimi.com/code/console"),
            note: "Sign in with Kimi Code, or paste its key.",
            auth: .device, tokenPlaceholder: "Paste the Kimi Code key"
        ),
        Entry(
            id: "qwen", name: "Qwen Token Plan", group: .subscription, logo: "qwen",
            keyURL: URL(string: "https://home.qwencloud.com/api-keys"),
            note: "Token Plan keys start with sk-sp-.",
            auth: .token, tokenPlaceholder: "Paste the sk-sp- token"
        ),
        Entry(
            id: "xiaomi", name: "Xiaomi MiMo Token Plan", group: .subscription, logo: "Xiaomi MiMo",
            keyURL: URL(string: "https://platform.xiaomimimo.com"),
            note: "Token Plan keys start with tp-.",
            auth: .token, tokenPlaceholder: "Paste the tp- token"
        ),
        Entry(
            id: "minimax", name: "MiniMax Coding Plan", group: .subscription, logo: "minimax",
            keyURL: URL(string: "https://www.minimax.io"),
            note: "Device sign-in, or paste a Coding Plan token.",
            auth: .token, tokenPlaceholder: "Paste the Coding Plan token"
        ),
        Entry(
            id: "byteplus", name: "BytePlus ModelArk Coding Plan", group: .subscription, logo: "bytedance",
            keyURL: URL(string: "https://www.byteplus.com/en/activity/codingplan"),
            note: "Paste the ModelArk Coding Plan key from the BytePlus console.",
            auth: .token, tokenPlaceholder: "Paste the ModelArk key"
        ),
        Entry(
            id: "commandcode", name: "Command Code", group: .subscription, logo: "commandcode",
            keyURL: URL(string: "https://commandcode.ai/studio"),
            note: "Requires Command Code Pro or higher. Keys start with user_.",
            auth: .token, tokenPlaceholder: "Paste the user_ key"
        ),
        Entry(
            id: "opencode-go", name: "OpenCode Go", group: .subscription, logo: "opencode",
            keyURL: URL(string: "https://opencode.ai/auth"),
            note: "Beta. Sign in to OpenCode Go, then paste its key.",
            auth: .token, tokenPlaceholder: "Paste the OpenCode key"
        ),
        Entry(
            id: "ollama-cloud", name: "Ollama Cloud", group: .subscription, logo: "ollama",
            keyURL: URL(string: "https://ollama.com"),
            note: "Paste the Ollama Cloud key from your account.",
            auth: .token, tokenPlaceholder: "Paste the Ollama key"
        ),
        Entry(
            id: "devin", name: "Devin", group: .subscription, logo: "devin",
            keyURL: URL(string: "https://app.devin.ai"),
            note: "Signs in on its own page and shows a code to paste back.",
            auth: .login
        ),
        Entry(
            id: "kiro", name: "Kiro", group: .subscription, logo: "kiro",
            keyURL: URL(string: "https://app.kiro.dev"),
            note: "One subscription behind Claude, DeepSeek, MiniMax, GLM and Qwen."
        ),

        // MARK: Usage-based
        Entry(
            id: "vertex", name: "Vertex", group: .usage, logo: "google",
            keyURL: URL(string: "https://console.cloud.google.com/iam-admin/serviceaccounts"),
            note: "Paste the service account JSON. The key mints the bearer.",
            auth: .token, tokenPlaceholder: "Paste the service account JSON"
        ),
        Entry(
            id: "openrouter", name: "OpenRouter", group: .usage, logo: "OpenRouter",
            keyURL: URL(string: "https://openrouter.ai/keys"),
            note: nil
        ),
        Entry(
            id: "deepseek", name: "DeepSeek", group: .usage, logo: "deepseek",
            keyURL: URL(string: "https://platform.deepseek.com/api_keys"),
            note: nil
        ),
        Entry(
            id: "groq", name: "Groq", group: .usage, logo: "Groq",
            keyURL: URL(string: "https://console.groq.com/keys"),
            note: nil
        ),
        Entry(
            id: "nvidia", name: "NVIDIA", group: .usage, logo: "nvidia",
            keyURL: URL(string: "https://build.nvidia.com/"),
            note: nil
        ),
        Entry(
            id: "together", name: "Together AI", group: .usage, logo: "together",
            keyURL: URL(string: "https://api.together.ai/settings/api-keys"),
            note: nil
        ),
        Entry(
            id: "fireworks", name: "Fireworks AI", group: .usage, logo: "fireworks",
            keyURL: URL(string: "https://fireworks.ai/account/api-keys"),
            note: nil
        ),
        Entry(
            id: "vercel", name: "Vercel AI Gateway", group: .usage, logo: "vercel",
            keyURL: URL(string: "https://vercel.com/ai-gateway"),
            note: nil
        ),
        Entry(
            id: "meta", name: "Meta", group: .usage, logo: "meta",
            keyURL: URL(string: "https://llama.developer.meta.com/"),
            note: nil
        ),
        Entry(
            id: "mistral", name: "Mistral", group: .usage, logo: "mistral",
            keyURL: URL(string: "https://console.mistral.ai/api-keys"),
            note: nil
        ),
        Entry(
            id: "opencode-zen", name: "OpenCode Zen", group: .usage, logo: "opencode",
            keyURL: URL(string: "https://opencode.ai/auth"),
            note: nil
        ),
        Entry(
            // Runs on this machine, so its "key" is whatever the server wants (often
            // nothing) and its address is the local one — the quickest way to route an
            // agent at a model you are already hosting.
            id: "lmstudio", name: "LM Studio", group: .usage, logo: "lmstudio",
            keyURL: URL(string: "https://lmstudio.ai"),
            note: "Local. Base URL is 127.0.0.1:1234 unless the server says otherwise.",
            auth: .token, tokenPlaceholder: "Paste any key the server expects (or a dash)"
        ),
        Entry(
            // `logo` here is not a file stem: the custom row has no vendor to draw, so it
            // gets the app's own mark rather than a monogram letter.
            id: "custom", name: "Custom provider", group: .usage, logo: "notch",
            keyURL: nil,
            note: "Any OpenAI-compatible endpoint: paste its key and its base URL."
        ),
    ]

    static let customID = "custom"

    /// Every provider the catalogue names. A connection whose provider is missing from
    /// this set is what the custom row owns, so it is shown there rather than dropped.
    static let curatedIDs: Set<String> = Set(curated.map(\.id)).subtracting([customID])

    /// Which group a provider belongs to, for a caller that needs to select the right
    /// tab before opening a row (the snapshot does; nothing else does today).
    static func group(for id: String) -> Group {
        curated.first { $0.id == id }?.group ?? .usage
    }

    /// The catalogue's own row for a provider, when it has one.
    ///
    /// A connection carries the label the user gave it ("opencode-go"), while the catalogue
    /// carries the name the provider is known by ("OpenCode Go") and the artwork to draw
    /// with it. A caller that shows connections beside the catalogue — the card page —
    /// wants the second, and falls back to the connection's own words when the provider is
    /// not curated.
    static func entry(for id: String) -> Entry? {
        curated.first { $0.id == id }
    }

    /// The rows for one group: the curated list, plus any connection whose provider is
    /// not in it. A credential the user added must never vanish from the panel because
    /// the catalogue has not heard of it — that reads as a lost key.
    static func entries(for group: Group, connected: [PassyClient.ProviderRow]) -> [Entry] {
        var rows = curated.filter { $0.group == group }
        let known = Set(curated.map(\.id))

        var extras: [Entry] = []
        for row in connected where !known.contains(row.provider) {
            let belongs = row.isSubscription ? Group.subscription : Group.usage
            guard belongs == group else { continue }
            if extras.contains(where: { $0.id == row.provider }) { continue }
            extras.append(
                // A connection added through the API carries its own label — the card
                // the user named — and showing the slug instead makes two connections to
                // the same vendor indistinguishable.
                Entry(
                    id: row.provider,
                    name: row.name.isEmpty ? row.provider : row.name,
                    group: group,
                    logo: row.provider,
                    keyURL: nil,
                    note: nil
                )
            )
        }

        // Custom is always last: it is the escape hatch, not a peer of the named ones.
        if let custom = rows.firstIndex(where: { $0.id == customID }) {
            let row = rows.remove(at: custom)
            rows.append(contentsOf: extras)
            rows.append(row)
        } else {
            rows.append(contentsOf: extras)
        }
        return rows
    }
}
