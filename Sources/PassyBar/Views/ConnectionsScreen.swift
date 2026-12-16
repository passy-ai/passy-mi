import AppKit
import SwiftUI

/// Connections: everything Passy can connect, split by how you pay for it, every row opening
/// its own panel in place.
///
/// Ported from `docs/connections.md` and `components/ProvidersScreen.tsx`. Three ideas carry
/// the page, and every rule below follows from one of them:
///
/// 1. **The type is the row; the account is what you can hold several of.** Two Claude Max
///    subscriptions are two accounts on one Claude row, not two rows.
/// 2. **A row opens in place and never navigates away** — one at a time, like Cards.
/// 3. **Authorisation is the mark's job, not a word**: a closed row says how it is billed
///    (`Subscription`, `Per-usage`, `Custom endpoint`) and never `(login)`.
///
/// One deliberate difference from the prototype: **the form is closed until you ask for it.**
/// The web page opened the form immediately when a row had no accounts, which put a `Key
/// name` field in front of someone who had only opened a row to look at it. Here every panel
/// ends in a button — `Sign in`, `Add another`, `Add key`, `Add endpoint` — and the fields
/// appear when that button is pressed. Traces always worked this way; now the whole page does.
struct ConnectionsScreen: View {
    @Environment(\.passyTheme) private var theme

    @State private var model: ConnectionsModel
    @FocusState private var searchFocused: Bool
    /// Called after any write lands. The pages share one document, so the one that changed it
    /// says so once, here, rather than each page polling for it.
    var onChanged: () -> Void = {}

    init(
        shelf: ConnShelf = .subscriptions,
        open: String? = nil,
        query: String? = nil,
        adding: Bool = false,
        prompt: ConnectionsModel.BrowserPrompt? = nil,
        device: ConnectionsModel.DevicePrompt? = nil,
        seeds: Bool = false,
        api: @escaping () -> PassyClient? = { nil },
        apiID: Int? = nil,
        onChanged: @escaping () -> Void = {}
    ) {
        _model = State(
            initialValue: {
                let made = ConnectionsModel(
                    shelf: shelf, open: open, adding: adding, prompt: prompt,
                    device: device, seeds: seeds
                )
                // A capture starts with the filter it was given. The running panel leaves
                // this nil and opens on the whole list.
                if let query { made.query = query }
                return made
            }()
        )
        self.api = api
        self.apiID = apiID
        self.onChanged = onChanged
    }

    /// Asked for a client rather than handed one: the gateway binds its port after this view
    /// exists, so a client frozen at init would be nil for the whole life of the page.
    private let api: () -> PassyClient?
    private let apiID: Int?

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            header.liftsOpenChipMenu()

            VStack(alignment: .leading, spacing: 0) {
                if model.shelf == .traces {
                    tracesList
                } else {
                    providersList
                }
            }
            .id(PageScrollAnchor.content(for: .providers))
        }
        .scrollTargetLayout()
        // The count under every row is the gateway's, so it is read when the page appears —
        // and again after each change, from the model's own actions. `apiID` is the port:
        // when the gateway finishes binding, this runs again with a client in hand.
        .task(id: apiID) {
            model.api = api()
            // The hook is set here rather than in `init`, because a View's `@State` model is
            // built before the view exists: a closure captured there would be a copy that
            // never sees the page its caller lives in.
            model.onChanged = onChanged
            await model.refresh()
        }
    }

    // MARK: Header

    private var header: some View {
        HStack(spacing: 6) {
            PageSearchField(
                text: $model.query,
                placeholder: model.shelf == .traces ? "Search traces" : "Search providers",
                width: PageSearchField.listWidth
            )

            // A mode chip, never a filter: it always shows a value and carries the count of
            // rows with at least one account — three Claude accounts still count one, because
            // the question is "how many of these are done".
            PageModeChip(
                title: model.shelf.rawValue,
                // Every option carries its count, whatever list is showing: the popover is
                // how you decide which list to open, and a blank count decides nothing.
                counts: [
                    ConnShelf.subscriptions.rawValue: model.connectedRows(in: .subscriptions),
                    ConnShelf.usage.rawValue: model.connectedRows(in: .usage),
                    ConnShelf.traces.rawValue: model.connectedServices,
                ],
                options: ConnShelf.allCases.map(\.rawValue)
            ) { title in
                guard let shelf = ConnShelf(rawValue: title) else { return }
                model.change(shelf)
            }

            Spacer(minLength: 0)

            Button {
                model.add()
            } label: {
                // Same plus as Cards, down to the weight: a bold 14pt glyph beside a
                // regular 16pt one reads as a different button even though both are 30pt
                // squares with the same fill.
                PageGlyph(symbol: "plus", size: 16, weight: .regular)
                    .foregroundStyle(PageStyle.ink(theme))
                    .frame(width: 30, height: 30)
                    .background(
                        PageStyle.fill(theme),
                        in: RoundedRectangle(cornerRadius: 10, style: .continuous)
                    )
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help(model.shelf == .traces ? "Add custom trace" : "Add custom provider")
        }
    }

    // MARK: Providers

    private var providersList: some View {
        VStack(spacing: 0) {
            ForEach(model.visibleRows) { row in
                ConnRowView(
                    mark: .brand(row.mark),
                    name: row.name,
                    secondLine: model.secondLine(for: row),
                    connected: !model.accounts(for: row.id).isEmpty,
                    open: model.openID == row.id,
                    reveal: model.scrollTarget == row.id
                ) {
                    model.toggle(row.id)
                } panel: {
                    ProviderPanel(
                        row: row,
                        accounts: model.accounts(for: row.id),
                        // A found login is a plan, so only a plan row may show it: the
                        // usage shelf's OpenAI API row answers to the same slug.
                        foundLogin: row.shelf == .subscriptions
                            ? model.found[model.rowslug(row)]
                            : nil,
                        adding: model.formOpenID == row.id,
                        backend: ConnectionsModel.backend(for: row),
                        busy: model.busyRow == row.id,
                        device: model.device,
                        browser: model.browser,
                        browserCode: $model.browserCode,
                        notice: model.notice,
                        onOpenForm: { model.openForm(row.id) },
                        onCloseForm: { model.formOpenID = nil },
                        onSignIn: { Task { await model.signIn(row: row) } },
                        onSignInReplace: { Task { await model.signIn(row: row, replace: true) } },
                        onCancelDevice: { Task { await model.cancelDeviceSignIn() } },
                        onCancelBrowser: { Task { await model.cancelBrowserSignIn() } },
                        onBrowserCode: { code in
                            Task { await model.submitBrowserCode(code) }
                        },
                        onSetupToken: { token in Task { await model.submitSetupToken(token) } },
                        onKey: { name, token in
                            Task { await model.addToken(row: row, name: name, token: token) }
                        },
                        onCustom: { name, url, token, wire in
                            Task {
                                await model.addCustom(row: row, name: name, url: url, token: token, wire: wire)
                            }
                        },
                        onRemove: { id in Task { await model.disconnect(id) } },
                        onRename: { model.renameAccount($0, to: $1, handle: $2, clearsHandle: $3) },
                        onReplaceKey: { id, token in
                            Task { await model.restoreKey(id, token: token) }
                        },
                        onReplaceURL: { id, url in
                            Task { await model.changeBaseURL(id, to: url) }
                        }
                    )
                }
            }
        }
    }

    // MARK: Traces

    private var tracesList: some View {
        VStack(spacing: 0) {
            ForEach(model.visibleServices) { service in
                let endpoints = model.endpoints(for: service)
                ConnRowView(
                    mark: .trace(service.id),
                    name: service.name,
                    secondLine: endpoints.isEmpty
                        ? "Traces"
                        : "Traces (\(endpoints.count) connected)",
                    connected: !endpoints.isEmpty,
                    open: model.openID == service.id,
                    reveal: model.scrollTarget == service.id
                ) {
                    model.toggle(service.id)
                } panel: {
                    TraceServicePanel(
                        service: service,
                        endpoints: endpoints,
                        adding: model.formOpenID == service.id,
                        onOpenForm: { model.openForm(service.id) },
                        onCloseForm: { model.formOpenID = nil },
                        onAdd: { model.addEndpoint(service: service, name: $0, url: $1, key: $2) },
                        onUpdate: { model.updateEndpoint($0) },
                        onRemove: { model.removeEndpoint($0) },
                        onTest: { await model.testEndpoint($0) }
                    )
                }
            }
        }
    }
}

// MARK: - One row

/// The row is the whole target: mark, name, second line, chevron. Its panel sits beneath it
/// and the list stays visible — a provider is one fact about one row.
///
/// The row bleeds 8pt into the gutter so its hover fill has room, while its text stays
/// aligned with every other line on the page. The panel does not bleed; it is inset instead,
/// or its fields would sit 8pt left of the page.
private struct ConnRowView<Panel: View>: View {
    @Environment(\.passyTheme) private var theme
    var mark: ConnectionsMark.Kind
    var name: String
    var secondLine: String
    /// The row is telling you something you have to do, not something you have.
    private var asksForWork: Bool {
        secondLine.contains("sign in") || secondLine.contains("needs its key")
            || secondLine.contains("needs its")
    }
    var connected: Bool
    var open: Bool
    var reveal: Bool
    var toggle: () -> Void
    @ViewBuilder var panel: Panel

    @State private var hovering = false

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Button(action: toggle) {
                HStack(alignment: .center, spacing: 12) {
                    VStack(alignment: .leading, spacing: 4) {
                        HStack(spacing: 6) {
                            ConnectionsMark(kind: mark, size: PageRowMetrics.mark)
                            Text(name)
                                .font(.system(size: PageRowMetrics.name))
                                .foregroundStyle(PageStyle.ink(theme))
                                .lineLimit(1)
                        }
                        // How it is billed, then — in green — how many accounts are behind
                        // it. The count is the only signal in a closed row that anything is
                        // connected, which is why it is the one thing allowed a colour.
                        Text(secondLine)
                            .font(.system(size: PageRowMetrics.detail))
                            // Green means connected. A row that needs a key or a new sign-in
                            // is the opposite of finished, so it gets the colour that asks
                            // for the one press it is waiting on.
                            .foregroundStyle(
                                asksForWork
                                    ? PageStyle.amber(theme)
                                    : (connected ? PageStyle.green(theme) : PageStyle.muted(theme))
                            )
                            .lineLimit(1)
                    }

                    Spacer(minLength: 0)

                    PageGlyph(symbol: "chevron.down", size: 15, weight: .medium)
                        .foregroundStyle(PageStyle.ink(theme).opacity(0.25))
                        .rotationEffect(open ? .degrees(180) : .zero)
                }
                .padding(.horizontal, 8)
                .padding(.vertical, 12)
                .background(hovering ? PageStyle.fill(theme) : .clear)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .padding(.horizontal, -8)
            .onHover { hovering = $0 }
            .help(open ? "Close \(name)" : "Configure \(name)")
            .background {
                if reveal {
                    ScrollsIntoView()
                }
            }

            if open {
                // Flush with the row's own gutter. The panel used to be inset another 8pt,
                // which put every label and field in the expanded form on a second margin
                // inside the first one: the form read as a sub-row of the row it belongs to.
                panel
                    .padding(.bottom, 12)
            }

            Rectangle()
                .fill(PageStyle.rule(theme))
                .frame(height: 1)
        }
    }
}

// MARK: - The provider panel

/// The accounts first, because they are facts, then the form, because it is an action —
/// and only when asked for.
private struct ProviderPanel: View {
    @Environment(\.passyTheme) private var theme
    var row: ConnRow
    var accounts: [ConnAccount]
    /// A login this machine already has for this plan, not yet connected. Drawn as the
    /// account it is, because the press that follows only confirms what the panel names.
    var foundLogin: FoundLogin?
    var adding: Bool
    /// What this row can do at the gateway — a sign-in, a pasted key, an endpoint, or
    /// nothing yet. It decides what the button under the accounts is allowed to promise.
    var backend: ConnectionsModel.Backend
    var busy: Bool
    var device: ConnectionsModel.DevicePrompt?
    var browser: ConnectionsModel.BrowserPrompt?
    @Binding var browserCode: String
    var notice: String?
    var onOpenForm: () -> Void
    var onCloseForm: () -> Void
    /// A sign-in, driven by the gateway: import the CLI's login, or start a device code.
    var onSignIn: () -> Void
    /// The press on a dead account's own row: sign the same login in again. It is not "add
    /// another", which is what produced two rows with one address after a re-login.
    var onSignInReplace: () -> Void
    var onCancelDevice: () -> Void
    var onCancelBrowser: () -> Void
    var onBrowserCode: (String) -> Void
    var onSetupToken: (String) -> Void
    /// A pasted key: the name it will wear, and the key itself.
    var onKey: (String, String) -> Void
    /// An endpoint: name, address, token, and how it speaks.
    var onCustom: (String, String, String, WireFormat) -> Void
    var onRemove: (String) -> Void
    /// connection id, name, handle, and whether the handle was emptied (which means no
    /// prefix at all, not the family's name).
    var onRename: (String, String, String, Bool) -> Void
    /// connection id, new secret.
    var onReplaceKey: (String, String) -> Void
    /// connection id, new address.
    var onReplaceURL: (String, String) -> Void

    /// The setup-token alternative to a Claude browser sign-in. Local to the panel because
    /// it is a scratch field: once the token lands the prompt it belongs to is gone.
    @State private var setupToken = ""
    @State private var setupOpen = false
    @State private var keyName = ""
    @State private var token = ""
    @State private var customName = ""
    @State private var url = ""
    @State private var wire: WireFormat = .auto
    /// `--conn-edit <account id>` opens this field in a capture. The field is reachable only
    /// by pressing the pencil inside an opened row, and an unphotographed affordance is one
    /// nobody can check.
    @State private var editingID: String? = ProviderPanel.editIDFromArguments()
    @State private var draftName = ""
    @State private var draftNick = ""
    /// Only ever a secret on its way to the gateway: a connection whose key is missing or
    /// refused, edited from the pencil that was the only thing on the row.
    @State private var draftKey = ""
    /// The address as it is being edited. Only a custom endpoint has one worth typing.
    @State private var draftURL = ""

    /// The account a capture asked to open the pencil for.
    static func editIDFromArguments() -> String? {
        let args = CommandLine.arguments
        guard let i = args.firstIndex(of: "--conn-edit"), i + 1 < args.count else { return nil }
        let id = args[i + 1]
        return id.isEmpty ? nil : id
    }

    private var canAdd: Bool {
        switch row.auth {
        case .login: true
        case .key: !token.trimmingCharacters(in: .whitespaces).isEmpty
        case .custom:
            !customName.trimmingCharacters(in: .whitespaces).isEmpty
                && !url.trimmingCharacters(in: .whitespaces).isEmpty
                && !token.trimmingCharacters(in: .whitespaces).isEmpty
        }
    }

    /// The next free label, so removing an account does not reuse its number.
    private var nextAccount: String {
        let used = accounts.map(\.label)
        var n = 1
        while used.contains("Account \(n)") { n += 1 }
        return "Account \(n)"
    }

    /// A connection on this row whose secret the gateway has no usable copy of. The row above
    /// says "Key needed", so the button under it has to be the one that supplies that key and
    /// not "Add another", which reads as creating a second connection and left the only cure
    /// for a refused key looking like the wrong button.
    private var needsKey: Bool {
        accounts.contains { $0.via == .key && $0.needsKey }
    }

    private var addTitle: String {
        if needsKey { return "Add key" }
        return switch backend {
        case .login, .device: accounts.isEmpty ? "Sign in" : "Add another"
        // A plan token is a key in every way the person pasting it cares about: the same
        // field, the same row, the same replacement. Calling the button "Add another" on the
        // one row that is asking for a key was the page hiding its own cure.
        case .token: accounts.isEmpty ? "Add token" : "Add another"
        case .key: accounts.isEmpty ? "Add provider" : "Add key"
        case .custom: "Add endpoint"
        case .none: ""
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            if !accounts.isEmpty {
                accountList
            } else if let foundLogin, !adding {
                foundRow(foundLogin)
            }

            if adding {
                form
            } else {
                footer
            }

            // The gateway's own words, under the row that caused them: a refusal that names
            // the cause ("claude credentials: no claudeAiOauth block") is worth more than a
            // button that silently does nothing.
            if let notice {
                Text(notice)
                    .font(.system(size: 10))
                    .lineSpacing(2)
                    .foregroundStyle(PageStyle.danger)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.top, 6)
            }
        }
    }

    /// What sits under the accounts when no form is open: the action this row can keep, or
    /// the truth that it has none yet.
    @ViewBuilder private var footer: some View {
        switch backend {
        case .none:
            Text("No backend for \(row.shortName) yet. The row is the plan, not a working sign-in.")
                .font(.system(size: 10))
                .lineSpacing(2)
                .foregroundStyle(PageStyle.muted(theme))
                .fixedSize(horizontal: false, vertical: true)
                .padding(.top, 6)

        default:
            if let device, device.rowID == row.id {
                devicePrompt(device)
            } else if let browser, browser.rowID == row.id {
                browserPrompt(browser)
            } else {
                HStack(spacing: 0) {
                    Spacer(minLength: 0)
                    PageQuietButton(
                        title: busy ? "Signing in…" : addTitle,
                        mark: backend.signsIn ? row.mark : nil,
                        glyph: backend.signsIn ? nil : "plus",
                        enabled: !busy
                    ) {
                        // A sign-in is one press. A key or an endpoint has fields, so it
                        // opens them first.
                        if backend.signsIn { onSignIn() } else { onOpenForm() }
                    }
                }
                .padding(.top, 4)

                // The browser tab is where this finishes, and it is not this panel. Saying
                // so is the difference between "working" and "stuck".
                if busy, case .login = backend {
                    Text("Opening the browser.")
                        .font(.system(size: 10))
                        .foregroundStyle(PageStyle.muted(theme))
                        .padding(.top, 4)
                }
            }
        }
    }

    /// The code, where to type it, and a way out. A device sign-in is the one flow that
    /// finishes somewhere else, so it has to keep looking unfinished here.
    private func devicePrompt(_ prompt: ConnectionsModel.DevicePrompt) -> some View {
        // Three short lines, no plate: the code and what to do with it belong to the waiting,
        // and a Cancel button on the code's line used to stretch that line so the three read
        // as three different blocks of a broken page.
        VStack(alignment: .leading, spacing: 4) {
            HStack(spacing: 6) {
                // One line, sized to its content: a selected code field grew past the row and
                // pushed the two buttons and the cancel mark off the panel, which is what made
                // an open provider look broken rather than busy.
                Text(prompt.code)
                    .font(.system(size: 12.5, weight: .medium))
                    .monospacedDigit()
                    .foregroundStyle(PageStyle.ink(theme))
                    .lineLimit(1)
                    .fixedSize()
                    .textSelection(.enabled)

                PageMiniButton(symbol: "doc.on.doc", help: "Copy the code") {
                    NSPasteboard.general.clearContents()
                    NSPasteboard.general.setString(prompt.code, forType: .string)
                }

                // The tab may have been closed: a device flow has to be able to open its own
                // page again without starting a second code.
                PageMiniButton(symbol: "arrow.up.right.square", help: "Open the page") {
                    if let link = URL(string: prompt.url) { NSWorkspace.shared.open(link) }
                }

                Spacer(minLength: 6)

                PageMiniButton(symbol: "xmark", help: "Cancel this sign-in") { onCancelDevice() }
            }

            Text("Waiting for \(row.shortName)…")
                .font(.system(size: 10))
                .foregroundStyle(PageStyle.muted(theme))
                .lineLimit(1)
                .truncationMode(.tail)
        }
        .padding(.top, 8)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    /// A sign-in that finishes in a browser tab this app opened.
    ///
    /// The waiting sentence is the whole point: the tab is outside the panel, so the panel has
    /// to keep saying the sign-in is not forgotten. Claude's page ends on a code, so the one
    /// flow with a paste step gets a field; the others finish on their own.
    private func browserPrompt(_ prompt: ConnectionsModel.BrowserPrompt) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text("Finish in the browser tab that just opened.")
                .font(.system(size: 10))
                .lineSpacing(2)
                .foregroundStyle(PageStyle.muted(theme))
                .fixedSize(horizontal: false, vertical: true)

            if prompt.paste {
                PageTextField(text: $browserCode, placeholder: "Paste the code from that page")

                HStack(spacing: 6) {
                    PageGhostButton(title: "Open again", height: 24) { open(prompt.url) }
                    Spacer(minLength: 0)
                    PagePrimaryButton(
                        title: "Finish",
                        height: 24,
                        enabled: !browserCode.trimmingCharacters(in: .whitespaces).isEmpty
                    ) {
                        onBrowserCode(browserCode.trimmingCharacters(in: .whitespaces))
                    }
                }
            } else {
                HStack(spacing: 6) {
                    PageGhostButton(title: "Open again", height: 24) { open(prompt.url) }
                    Spacer(minLength: 0)
                }
            }

            if prompt.setupToken {
                if setupOpen {
                    PageTextField(text: $setupToken, placeholder: "sk-ant-oat…")
                    HStack(spacing: 6) {
                        Text("From claude setup-token.")
                            .font(.system(size: 10))
                            .foregroundStyle(PageStyle.muted(theme))
                        Spacer(minLength: 0)
                        PagePrimaryButton(
                            title: "Use token",
                            height: 24,
                            enabled: !setupToken.trimmingCharacters(in: .whitespaces).isEmpty
                        ) {
                            onSetupToken(setupToken)
                        }
                    }
                } else {
                    PageGhostButton(title: "Paste a setup token instead", height: 24) {
                        setupOpen = true
                    }
                }
            }

            HStack {
                Text("Waiting for \(row.shortName)…")
                    .font(.system(size: 10))
                    .foregroundStyle(PageStyle.muted(theme))
                Spacer(minLength: 0)
                PageGhostButton(title: "Cancel", height: 24) { onCancelBrowser() }
            }
        }
        .padding(.top, 8)
    }

    private func open(_ url: String) {
        guard let link = URL(string: url) else { return }
        NSWorkspace.shared.open(link)
    }

    // MARK: Accounts

    /// What the probe found, in the shape of an account row: a tick, the address, and where
    /// it came from. The button under it is still the sign-in, so this is a preview of the
    /// press, not a second way to do it.
    private func foundRow(_ found: FoundLogin) -> some View {
        VStack(spacing: 0) {
            Rectangle()
                .fill(PageStyle.rule(theme).opacity(0.7))
                .frame(height: 1)

            HStack(spacing: 8) {
                PageGlyph(symbol: "checkmark", size: 11, weight: .bold)
                    .foregroundStyle(PageStyle.green(theme))
                    .padding(.leading, -1)

                Text(found.account.isEmpty ? "this Mac" : found.account)
                    .font(.system(size: 11.5))
                    .foregroundStyle(PageStyle.ink(theme))
                    .lineLimit(1)
                    .truncationMode(.middle)

                Spacer(minLength: 4)

                Text("Found on this Mac")
                    .font(.system(size: 10))
                    .foregroundStyle(PageStyle.muted(theme))
                    .lineLimit(1)
                    .fixedSize()
            }
            .padding(.leading, 12)
            .padding(.trailing, 14)
            .frame(height: 30)
        }
        .padding(.trailing, -14)
    }

    private var accountList: some View {
        // Full bleed, because the account row is the row above it continued: the checkmark
        // starts where the provider's mark starts, and the disconnect sits where the chevron
        // sits. The panel's own inset is for prose and buttons, not for facts.
        VStack(spacing: 0) {
            ForEach(accounts) { account in
                Rectangle()
                    .fill(PageStyle.rule(theme).opacity(0.7))
                    .frame(height: 1)

                HStack(spacing: 8) {
                    // The symbol's own bearing is 1pt at this size; pulled back so the
                    // tick's edge and the provider's mark start on the same line. A
                    // connection that cannot authenticate gets a key instead of a tick:
                    // the mark is the one thing read before the words.
                    PageGlyph(
                        symbol: account.needsKey ? "key" : (account.needsLogin ? "exclamationmark" : "checkmark"),
                        size: account.needsKey || account.needsLogin ? 12 : 11,
                        weight: .bold
                    )
                    .foregroundStyle(account.needsKey || account.needsLogin
                        ? PageStyle.amber(theme) : PageStyle.green(theme))
                    // The tick's own bearing is 1pt at this size; the key and the
                    // exclamation are wider glyphs and sat under the row's edge.
                    .padding(.leading, 2)

                    Text(account.label)
                        .font(.system(size: 11.5))
                        .foregroundStyle(PageStyle.ink(theme))
                        .lineLimit(1)
                        .truncationMode(.middle)

                    Spacer(minLength: 4)

                    if account.needsLogin {
                        // Whose login it is belongs in the row, so the press says which
                        // account it will replace instead of naming "again" a problem the
                        // person may not remember having.
                        Button(action: onSignInReplace) {
                            HStack(spacing: 4) {
                                PageProviderMark(provider: row.mark, size: 11)
                                Text("Sign in")
                                    .font(.system(size: 10, weight: .medium))
                            }
                            .foregroundStyle(PageStyle.amber(theme))
                            .contentShape(Rectangle())
                        }
                        .buttonStyle(.plain)
                        .disabled(busy)
                        .help("Sign in to \(account.label)")
                    } else {
                        Text(account.needsKey
                            ? "Key needed"
                            : (account.kind == .subscriptions ? "Subscription" : "Per-usage"))
                            .font(.system(size: 10))
                            .foregroundStyle(account.needsKey
                                ? PageStyle.amber(theme) : PageStyle.muted(theme))
                    }

                    if let wire = account.wire {
                        Text(wire.short)
                            .font(.system(size: 10))
                            .foregroundStyle(PageStyle.muted(theme).opacity(0.8))
                            .help(wire.label)
                    }

                    // The handle, on the row that owns it. It is what an agent's config
                    // names (`claude/claude-opus-4-1`), and it was the one fact about a
                    // connection the panel never showed: people had to guess it from the
                    // label, and a guess that was wrong read as a model that does not exist.
                    if !account.nick.isEmpty, !account.noPrefix {
                        Text(account.nick + "/")
                            .font(.system(size: 10, design: .monospaced))
                            .foregroundStyle(PageStyle.muted(theme))
                            .help("Models on this connection are addressed as \(account.nick)/<model>")
                    }

                    // Both of these are yours to name: the label and the handle. The label
                    // used to be locked on a signed-in account because its identity comes
                    // from the provider, which is why two Claude seats were both "Claude
                    // Code" and both answered to `claude`. The name a person chose is how
                    // they tell their own connections apart.
                    PageMiniButton(
                        symbol: "pencil",
                        help: account.via == .key
                            ? (account.needsKey ? "Add the key" : "Edit name, handle and key")
                            : "Edit name and handle"
                    ) {
                        editingID = editingID == account.id ? nil : account.id
                        draftName = account.label
                        draftNick = account.nick
                        draftKey = ""
                        draftURL = account.base
                    }

                    PageMiniButton(symbol: "xmark", help: "Disconnect") {
                        onRemove(account.id)
                        if editingID == account.id { editingID = nil }
                    }
                }
                .padding(.vertical, 6)

                if editingID == account.id {
                    renameField(for: account)
                }
            }

            Rectangle()
                .fill(PageStyle.rule(theme).opacity(0.7))
                .frame(height: 1)
                .padding(.bottom, 8)
        }
        .padding(.horizontal, -8)
    }

    /// Whether a typed handle is one the gateway would take: lowercase letters, digits and
    /// single hyphens, not starting or ending with one. The vendor-word rule stays the
    /// gateway's, because that list is the list of provider kinds and a copy here would drift.
    static func isHandle(_ text: String) -> Bool {
        // 97...122 is a...z, 48...57 is 0...9, 45 is the hyphen.
        var lastHyphen = true
        for scalar in text.unicodeScalars {
            let v = scalar.value
            if (v >= 97 && v <= 122) || (v >= 48 && v <= 57) {
                lastHyphen = false
            } else if v == 45 {
                if lastHyphen { return false }
                lastHyphen = true
            } else {
                return false
            }
        }
        return !lastHyphen
    }

    /// Renaming opens one field in place, because the fact you came to change is one line of
    /// the row rather than a screen. Only the name and the handle move: the connection keeps
    /// its row, its spend and its cap.
    ///
    /// A signed-in connection used to have no way in at all, so every Claude seat was named
    /// "Claude Code" and every one of them answered to `claude`. The label and the handle are
    /// the two things a person needs to tell their own seats apart, and neither belongs to the
    /// vendor.
    private func renameField(for account: ConnAccount) -> some View {
        let isKey = account.via == .key
        let handle = draftNick.trimmingCharacters(in: .whitespaces)
        let handleOK = handle.isEmpty || Self.isHandle(handle)
        // What the line under the field names is what saving would do: the handle as it is
        // in the box. Empty is a real answer now, not a gap that needs filling.
        let shown = handle
        return VStack(alignment: .leading, spacing: 4) {
            Text(isKey ? "Key name" : "Name")
                .font(.system(size: 10))
                .foregroundStyle(PageStyle.muted(theme))

            PageTextField(text: $draftName, placeholder: isKey ? "Default key" : account.label)

            Text("Handle")
                .font(.system(size: 10))
                .foregroundStyle(PageStyle.muted(theme))

            PageTextField(text: $draftNick, placeholder: "Optional")

            // The gateway takes the handle or refuses it, but only after the round trip, and
            // the answer it gives for "Claude Code" is about lowercase letters rather than
            // about the space. Saying it beside the field is the difference between a form
            // that works and a form that argues.
            Text(handleOK
                ? (shown.isEmpty
                    ? "Agents address these models by the provider's own ids."
                    : "Agents address these models as \(shown)/<model>")
                : "A handle is lowercase letters, digits and single hyphens. Changing it renames every id on this connection, so an agent still on the old one stops finding them.")
                .font(.system(size: 10))
                .foregroundStyle(handleOK ? PageStyle.muted(theme) : PageStyle.amber(theme))
                .fixedSize(horizontal: false, vertical: true)

            // The pencil is the only way into this row, so the press that fixes a refused key
            // has to be in here. It used to say "Key needed" on the row and open a form with
            // nowhere to put one, which is a dead end with a Save button on it.
            //
            // On every key connection, not only the broken ones: a key that still works is
            // exactly the one somebody replaces a month later, and before this the only way
            // to change it was to delete the connection, which took its spend, its cap and
            // its card with it.
            // The address, on every connection that was made by hand. A custom endpoint is
            // a URL somebody typed, and the only way to correct one used to be deleting the
            // connection, which took its spend, its cap and its card with it.
            if isKey, row.auth == .custom {
                Text("Endpoint URL")
                    .font(.system(size: 10))
                    .foregroundStyle(PageStyle.muted(theme))

                PageTextField(text: $draftURL, placeholder: account.base)

                Text("Leave it as it is to keep this address, or type another one. The row keeps its spend, its cap and its card.")
                    .font(.system(size: 10))
                    .lineSpacing(2)
                    .foregroundStyle(PageStyle.muted(theme))
                    .fixedSize(horizontal: false, vertical: true)
            }

            if isKey {
                Text("API key")
                    .font(.system(size: 10))
                    .foregroundStyle(PageStyle.muted(theme))

                PageTextField(
                    text: $draftKey,
                    placeholder: account.needsKey
                        ? "Paste your \(row.shortName) key"
                        : "Paste a new key to replace this one"
                )
            }

            if isKey {
                Text(
                    account.needsKey
                        ? "A new key takes over this row: same spend, same cap, same card. The handle is what agents address: claude/opus."
                        : "Leave the key empty to keep the one this row has, or paste a new one: it takes the row over with the same spend, cap and card."
                )
                .font(.system(size: 10))
                .lineSpacing(2)
                .foregroundStyle(PageStyle.muted(theme))
                .fixedSize(horizontal: false, vertical: true)
            }

            HStack(spacing: 6) {
                PageGhostButton(title: "Cancel", height: 28) { editingID = nil }
                Spacer(minLength: 0)
                PagePrimaryButton(
                    title: "Save",
                    height: 28,
                    enabled: !draftName.trimmingCharacters(in: .whitespaces).isEmpty && handleOK
                ) {
                    let typed = draftKey.trimmingCharacters(in: .whitespaces)
                    if !typed.isEmpty { onReplaceKey(account.id, typed) }
                    let address = draftURL.trimmingCharacters(in: .whitespaces)
                    if !address.isEmpty, address != account.base {
                        onReplaceURL(account.id, address)
                    }
                    onRename(
                        account.id,
                        draftName.trimmingCharacters(in: .whitespaces),
                        handle,
                        handle.isEmpty
                    )
                    draftKey = ""
                    draftURL = ""
                    editingID = nil
                }
            }
            .padding(.top, 4)
        }
        .padding(.bottom, 8)
        // A capture opens this field with `--conn-edit`, which sets the id without the press
        // that fills the drafts, so the photographed form showed an empty name and a Save
        // that could not be pressed: a form nobody sees. Pressing the pencil in the panel
        // still sets them itself.
        .onAppear {
            guard draftName.isEmpty, draftNick.isEmpty,
                  let account = accounts.first(where: { $0.id == editingID }) else { return }
            draftName = account.label
            draftNick = account.nick
            draftURL = account.base
        }
    }

    // MARK: Form

    @ViewBuilder
    private var form: some View {
        VStack(alignment: .leading, spacing: 0) {
            switch backend {
            case .login, .device:
                // A sign-in has no fields: the account is the provider's to report, and the
                // CLI or the device code holds the credential. Reached only by a capture
                // that opened the form on a plan row, so it says what the button does.
                Text("Nothing to type: this row imports the login the CLI already made, or opens the CLI's own sign-in.")
                    .font(.system(size: 10))
                    .lineSpacing(2)
                    .foregroundStyle(PageStyle.muted(theme))
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.top, 4)

            case .token, .key:
                field("Key name", text: $keyName, placeholder: "Default key")
                    .padding(.top, 4)
                field(
                    backend.isPlanToken ? "Plan token" : "API key",
                    text: $token,
                    placeholder: "Paste your \(row.shortName) \(backend.isPlanToken ? "token" : "key")"
                )
                .padding(.top, 8)

                Text(
                    needsKey
                        ? "This replaces the key on \(accounts.first { $0.via == .key && $0.needsKey }?.label ?? row.shortName). The connection keeps its row, its spend and its card."
                        : backend.isPlanToken
                            ? "A plan token rather than a metered key: requests spend against \(row.shortName), not per token."
                            : row.billed == .subscriptions
                                ? "Your \(row.name) plan key. Requests count against the plan rather than a per-token balance."
                                : "Billed per token by \(row.biller)."
                )
                .font(.system(size: 10))
                .lineSpacing(2)
                .foregroundStyle(PageStyle.muted(theme))
                .fixedSize(horizontal: false, vertical: true)
                .padding(.top, 4)

            case .custom:
                field("Name", text: $customName, placeholder: "My gateway")
                    .padding(.top, 4)
                field("Base URL", text: $url, placeholder: "https://domain.com/v1")
                    .padding(.top, 8)
                field("API token", text: $token, placeholder: "Paste your token")
                    .padding(.top, 8)
                // How it speaks, after the credential it speaks with: the token is what the
                // gateway needs to make a first call, and the wire format is the refinement
                // for the endpoint that answers that call strangely.
                wireField
                    .padding(.top, 8)
                // No trailing sentence: the wire field above already says what it speaks, and
                // a sentence about it would be the same fact twice.

            case .none:
                EmptyView()
            }

            HStack(spacing: 6) {
                Spacer(minLength: 0)
                if backend.signsIn {
                    PageQuietButton(title: addTitle, mark: row.mark, glyph: nil, enabled: canAdd) { commit() }
                } else {
                    PagePrimaryButton(title: addTitle, height: 26, enabled: canAdd) { commit() }
                }
            }
            .padding(.top, 10)

            // A sign-in is not a key: it has no key name to carry to Utility, so the sentence
            // about a second account's cap would be describing something else.
            //
            // And not while a dead key is what this form is fixing. "Another account is a new
            // key" sat under a field whose whole job was to replace the key on the screen, so
            // it read as a warning against pressing the button above it.
            if !accounts.isEmpty && !backend.signsIn && !needsKey {
                Text("Another account of \(row.shortName) is a new key, so it gets its own row on Utility and its own cap.")
                    .font(.system(size: 10))
                    .lineSpacing(2)
                    .foregroundStyle(PageStyle.muted(theme))
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.top, 6)
            }
        }
    }

    private var wireField: some View {
        VStack(alignment: .leading, spacing: 4) {
            Text("Wire format")
                .font(.system(size: 10))
                .foregroundStyle(PageStyle.muted(theme))
            PageSelectField(
                value: wire.label,
                options: WireFormat.allCases.map(\.label)
            ) { label in
                wire = WireFormat.allCases.first { $0.label == label } ?? .auto
            }
        }
        // The select's menu is drawn in the page, so it has to be drawn after the row below
        // it — the same lift a chip row takes.
        .liftsOpenChipMenu()
    }

    /// A labelled field, the label 10pt and 4pt above its well — the panel's one rhythm.
    private func field(_ label: String, text: Binding<String>, placeholder: String) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(label)
                .font(.system(size: 10))
                .foregroundStyle(PageStyle.muted(theme))
            PageTextField(text: text, placeholder: placeholder)
        }
    }

    private func commit() {
        // The credential goes to the gateway's store, not into the page's model: what a row
        // keeps is the name you will see and how it is billed.
        switch backend {
        case .token, .key:
            onKey(keyName.trimmingCharacters(in: .whitespaces), token)
        case .custom:
            onCustom(
                customName.trimmingCharacters(in: .whitespaces),
                url.trimmingCharacters(in: .whitespaces),
                token,
                wire
            )
        case .login, .device, .none:
            break
        }
        // The form closes when the gateway has taken the credential, not when the button is
        // pressed: a refusal must not eat the key that was typed into it.
    }

}

// MARK: - The trace panel

private struct TraceServicePanel: View {
    @Environment(\.passyTheme) private var theme
    var service: TraceService
    var endpoints: [ConnEndpoint]
    var adding: Bool
    var onOpenForm: () -> Void
    var onCloseForm: () -> Void
    /// name, url, key
    var onAdd: (String, String, String) -> Void
    var onUpdate: (ConnEndpoint) -> Void
    var onRemove: (String) -> Void
    /// Sends a probe span and answers what the gateway said about it.
    var onTest: (String) async -> String

    @State private var editingID: String?
    /// The answer to the last probe, per endpoint, shown under its own row.
    @State private var testAnswer: [String: String] = [:]
    @State private var testingID: String?

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            if !endpoints.isEmpty {
                VStack(spacing: 0) {
                    ForEach(endpoints) { endpoint in
                        Rectangle()
                            .fill(PageStyle.rule(theme).opacity(0.7))
                            .frame(height: 1)

                        HStack(spacing: 8) {
                            // Ticked and pulled back the same as a provider's account row:
                            // the sink's tick starts where the service's mark starts.
                            PageGlyph(symbol: "checkmark", size: 11, weight: .bold)
                                .foregroundStyle(PageStyle.green(theme))
                                .padding(.leading, -1)

                            Text(endpoint.url)
                                .font(.system(size: 11.5))
                                .foregroundStyle(PageStyle.ink(theme))
                                .lineLimit(1)
                                .truncationMode(.middle)

                            Spacer(minLength: 4)

                            PageMiniButton(symbol: "pencil", help: "Edit endpoint") {
                                editingID = editingID == endpoint.id ? nil : endpoint.id
                            }
                            PageMiniButton(
                                symbol: testingID == endpoint.id ? "ellipsis" : "paperplane",
                                help: "Send a test span"
                            ) {
                                guard testingID == nil else { return }
                                testingID = endpoint.id
                                Task {
                                    let answer = await onTest(endpoint.id)
                                    testAnswer[endpoint.id] = answer
                                    testingID = nil
                                }
                            }
                            PageMiniButton(symbol: "xmark", help: "Disconnect") {
                                onRemove(endpoint.id)
                                if editingID == endpoint.id { editingID = nil }
                            }
                        }
                        .padding(.vertical, 6)

                        if let answer = testAnswer[endpoint.id] {
                            Text(answer)
                                .font(.system(size: 10))
                                .foregroundStyle(
                                    answer.hasPrefix("Delivered")
                                        ? PageStyle.green(theme)
                                        : PageStyle.danger
                                )
                                .fixedSize(horizontal: false, vertical: true)
                                .padding(.bottom, 6)
                        }

                        // Editing an endpoint opens the same three fields inline: the fact
                        // you came to change is on one line of a row you can already see.
                        if editingID == endpoint.id {
                            TraceFields(
                                service: service,
                                existing: endpoint,
                                onSave: { name, url, key in
                                    onUpdate(ConnEndpoint(id: endpoint.id, serviceID: endpoint.serviceID, name: name, url: url, key: key))
                                    editingID = nil
                                },
                                onCancel: { editingID = nil }
                            )
                        }
                    }

                    Rectangle()
                        .fill(PageStyle.rule(theme).opacity(0.7))
                        .frame(height: 1)
                        .padding(.bottom, 8)
                }
                .padding(.horizontal, -8)
            }

            if adding {
                TraceFields(
                    service: service,
                    existing: nil,
                    onSave: { name, url, key in
                        onAdd(name, url, key)
                        onCloseForm()
                    },
                    onCancel: { onCloseForm() }
                )
            } else {
                HStack(spacing: 0) {
                    Spacer(minLength: 0)
                    PageQuietButton(
                        title: endpoints.isEmpty ? "Add endpoint" : "Add another",
                        mark: nil,
                        glyph: "plus",
                        action: onOpenForm
                    )
                }
                .padding(.top, 4)
            }
        }
    }
}

/// The three fields an endpoint is: a name (only when the row does not fix it), a URL, and
/// the key it authenticates with. A key may be empty; the name and URL may not.
private struct TraceFields: View {
    @Environment(\.passyTheme) private var theme
    var service: TraceService
    var existing: ConnEndpoint?
    var onSave: (String, String, String) -> Void
    var onCancel: () -> Void

    @State private var name = ""
    @State private var url = ""
    @State private var key = ""
    @State private var loaded = false

    private var canSave: Bool {
        let fixed = service.blank ? name : service.name
        return !fixed.trimmingCharacters(in: .whitespaces).isEmpty
            && !url.trimmingCharacters(in: .whitespaces).isEmpty
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            if service.blank {
                field("Name", text: $name, placeholder: "Honeycomb")
            }

            field("URL", text: $url, placeholder: "https://domain.com/v1/traces")
                .padding(.top, service.blank ? 8 : 0)
            field("Key", text: $key, placeholder: service.keyHint.isEmpty ? "Paste the trace key" : service.keyHint)
                .padding(.top, 8)

            HStack(spacing: 6) {
                PageGhostButton(title: "Cancel", height: 30, action: onCancel)
                Spacer(minLength: 0)
                PagePrimaryButton(title: existing == nil ? "Add endpoint" : "Save", height: 30, enabled: canSave) {
                    onSave(
                        service.blank ? name.trimmingCharacters(in: .whitespaces) : service.name,
                        url.trimmingCharacters(in: .whitespaces),
                        key.trimmingCharacters(in: .whitespaces)
                    )
                }
            }
            .padding(.top, 10)
        }
        .onAppear {
            guard !loaded else { return }
            loaded = true
            name = existing?.name ?? (service.blank ? "" : service.name)
            url = existing?.url ?? service.url
            key = existing?.key ?? ""
        }
    }

    private func field(_ label: String, text: Binding<String>, placeholder: String) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(label)
                .font(.system(size: 10))
                .tracking(0.25)
                .foregroundStyle(PageStyle.muted(theme))
            PageTextField(text: text, placeholder: placeholder)
        }
    }
}

// MARK: - Marks

/// The mark a Connections row wears: the vendor's own artwork, in ink.
///
/// Provider marks are **ink artwork**, not a coloured tile: a row here is the thing you are
/// choosing between, so the shape has to be the brand's. Trace marks are ink and nothing else,
/// because that list is read down a column of URLs. `--marks` photographs every one of them,
/// so a missing file is a hole in a picture rather than a wrong-looking row.
struct ConnectionsMark: View {
    enum Kind {
        /// A `Resources/Logos` stem, already resolved by the caller (`glm` → `zhipu`).
        case brand(String)
        /// A trace service: Laminar, Langfuse, LangSmith, Custom.
        case trace(String)
    }

    @Environment(\.passyTheme) private var theme
    var kind: Kind
    var size: CGFloat

    var body: some View {
        switch kind {
        case let .brand(mark):
            if mark == "custom" {
                // No third party to credit: the row wears the app's own mark, exactly as the
                // Custom trace row does.
                PassyMarkView(size: size)
            } else if let brand = MarkBrand.brand(for: mark) {
                BrandMarkView(brand: brand, size: size)
                    .foregroundStyle(PageStyle.ink(theme).opacity(0.86))
            } else if let stem = ModelLogo.stem(for: mark, provider: mark),
                      let image = ModelLogo.image(for: stem, tint: NSColor(PageStyle.ink(theme)), alwaysTint: true) {
                Image(nsImage: image)
                    .resizable()
                    .interpolation(.high)
                    .scaledToFit()
                    .frame(width: size, height: size)
            } else {
                // Unknown vendor, same answer as everywhere else: the app's own mark, because
                // there is no third party to credit and a letter tile credits one that was
                // made up from the first character.
                PassyMarkView(size: size)
            }

        case let .trace(id):
            switch id {
            case "laminar":
                ConnectingLaminarMark()
                    .fill(PageStyle.ink(theme), style: FillStyle(eoFill: true))
                    .frame(width: size, height: size)
            case "langwatch":
                // No artwork ships for it, and the app's own mark credits the wrong party:
                // a trace is a signal over time, and this list reads as marks rather than
                // logos once one is missing.
                PageGlyph(symbol: "waveform", size: size, weight: .regular)
                    .foregroundStyle(PageStyle.ink(theme))
            case "langfuse":
                // The braid is a bitmap whose own red-and-blue is exactly what this list
                // does not print; template rendering keeps the shape and takes the ink.
                if let image = ConnectionsModel.bitmap("langfuse", tint: NSColor(PageStyle.ink(theme))) {
                    Image(nsImage: image)
                        .resizable()
                        .interpolation(.high)
                        .scaledToFit()
                        .frame(width: size, height: size)
                } else {
                    PageGlyph(symbol: "circle", size: size, weight: .regular)
                        .foregroundStyle(PageStyle.ink(theme))
                }
            default:
                if let stem = ModelLogo.stem(for: id, provider: id),
                   let image = ModelLogo.image(for: stem, tint: NSColor(PageStyle.ink(theme)), alwaysTint: true) {
                    Image(nsImage: image)
                        .resizable()
                        .interpolation(.high)
                        .scaledToFit()
                        .frame(width: size, height: size)
                } else {
                    // Custom trace: the app's own mark, because there is no third party to
                    // credit — the same tile the Custom provider row wears.
                    PassyMarkView(size: size)
                }
            }
        }
    }
}

/// Laminar's own mark: the disc from their favicon, with the D cut out of it.
private struct ConnectingLaminarMark: Shape {
    func path(in rect: CGRect) -> Path {
        var path = Path()
        path.addEllipse(in: CGRect(x: 0, y: 0, width: 24, height: 24))

        let top: CGFloat = 5.92, bottom: CGFloat = 18.08
        let left: CGFloat = 6.05, right: CGFloat = 17.94
        let radius = (bottom - top) / 2
        let mid = (top + bottom) / 2
        var d = Path()
        d.move(to: CGPoint(x: left, y: top))
        d.addLine(to: CGPoint(x: right - radius, y: top))
        d.addArc(center: CGPoint(x: right - radius, y: mid), radius: radius,
                 startAngle: .degrees(-90), endAngle: .degrees(90), clockwise: false)
        d.addLine(to: CGPoint(x: left, y: bottom))
        d.closeSubpath()
        path.addPath(d)

        let scale = min(rect.width, rect.height) / 24
        return path.applying(CGAffineTransform(scaleX: scale, y: scale))
    }
}

// MARK: - Model

enum ConnShelf: String, CaseIterable {
    case subscriptions = "Subscriptions"
    case usage = "Per-usage"
    case traces = "Traces"

    /// The words the capture flags use (`--conn-shelf usage`), beside the words the page
    /// prints. A raw-value lookup answered nil for `usage`, so the capture fell back to
    /// Subscriptions and photographed the wrong list while the flag looked accepted.
    init?(flag: String) {
        switch flag.lowercased() {
        case "subscriptions", "subscription": self = .subscriptions
        case "usage", "per-usage": self = .usage
        case "traces", "trace": self = .traces
        default: return nil
        }
    }
}

enum ConnAuth { case login, key, custom }

/// A login the probe found on this Mac that is not connected here yet.
struct FoundLogin: Equatable {
    var account: String
    var plan: String
}

enum WireFormat: String, CaseIterable, Identifiable {
    case auto
    case openAICompletions
    case anthropicMessages
    case openAIResponses

    var id: String { rawValue }

    var label: String {
        switch self {
        case .auto: "Auto (detect)"
        case .openAICompletions: "OpenAI completions"
        case .anthropicMessages: "Anthropic messages"
        case .openAIResponses: "OpenAI responses"
        }
    }

    /// The account line has one word of room, and "OpenAI completions" is not one word.
    var short: String {
        switch self {
        case .auto: "Auto"
        case .openAICompletions: "OpenAI comp."
        case .anthropicMessages: "Anthropic"
        case .openAIResponses: "OpenAI resp."
        }
    }
}

/// A row of the catalogue: a provider type, never an account.
struct ConnRow: Identifiable, Sendable {
    var id: String
    /// The name the list prints — `Claude Max / Pro`, `GitHub Copilot`.
    var name: String
    /// The name the panel prints — `Claude`, `Copilot` (it is a fact inside a row that
    /// already names the plan).
    var shortName: String
    /// The `Resources/Logos` stem whose mark the row wears — already resolved
    /// (`glm` → `zhipu`, since GLM is Z.ai's product and the bundle carries Zhipu's mark).
    var mark: String
    var auth: ConnAuth
    var shelf: ConnShelf
    /// Who sends the invoice when it is not the row's own name.
    var biller: String

    var billed: ConnShelf { shelf }
}

struct ConnAccount: Identifiable, Equatable {
    var id: String
    var rowID: String
    var kind: ConnShelf
    /// The email for a sign-in, the key's name for a pasted credential.
    var label: String
    var via: ConnAuth
    var wire: WireFormat?
    /// The gateway cannot read this connection's secret: it is listed, and it cannot make a
    /// request. Saying so is the difference between "connected" and "connected in name".
    var needsKey = false
    /// The login behind this subscription was revoked, so its plan cannot answer until
    /// somebody signs in again. The credential file is still there, which is why the row
    /// needs the gateway's word for it rather than the file's.
    var needsLogin = false
    /// The vendor slug, so the account's own mark can sit on the press that fixes it.
    var mark = ""
    /// The handle this connection's models are addressed by (`claude/…`). What an agent's
    /// config names, so it belongs on the row: without it a person had to guess it from the
    /// connection's label, which is exactly what made the ids hard to find.
    var nick = ""
    /// The address this connection talks to. Editable for a custom endpoint, where it is a
    /// URL somebody typed; a login's address comes from the login.
    var base = ""
    /// The handle was cleared on purpose, so the models answer to the vendor's own ids.
    var noPrefix = false
}

struct TraceService: Identifiable, Sendable {
    var id: String
    var name: String
    var url: String
    var keyHint: String
    var blank = false
}

struct ConnEndpoint: Identifiable, Equatable {
    var id: String
    /// The service this endpoint belongs to. Stored rather than inferred from the display
    /// name: a custom endpoint named `Laminar` must stay in Custom, where it was added.
    var serviceID: String
    var name: String
    var url: String
    var key: String
}

@MainActor
@Observable
final class ConnectionsModel {
    var shelf: ConnShelf
    var query = ""
    var openID: String?
    var formOpenID: String?
    /// The row the header's plus just opened, so it can scroll itself into view: Custom is
    /// the last row, and opening a row below the fold reads as nothing happening.
    var scrollTarget: String?
    var accounts: [ConnAccount]
    var endpoints: [ConnEndpoint]
    /// Rows whose plan already has a login on this machine, by the gateway's own probe.
    /// Read when the page appears, so a closed row can say "1 found" instead of offering a
    /// sign-in that turns out to be a one-click import, and the opened row can name the
    /// account before the press rather than after it.
    var found: [String: FoundLogin] = [:]

    /// The gateway, when there is one. Nil in a capture that did not ask for it: the page
    /// then draws the design's own example rather than an empty list, which is what every
    /// screenshot in this repo was taken against.
    var api: PassyClient?
    /// Called after any write lands, so the pages that read the same document (the card
    /// editor's provider list, the models page, the flow) do not keep showing the world as
    /// it was before the press.
    var onChanged: () -> Void = {}
    /// True once the gateway has answered, so "nothing connected" can be told from
    /// "not asked yet".
    private(set) var loaded = false
    /// The last refusal, in the page's words, under the row that caused it.
    var notice: String?
    /// The row whose sign-in is in flight.
    var busyRow: String?
    /// A device sign-in waiting for its code to be typed on the provider's page.
    var device: DevicePrompt?
    private var polling: Task<Void, Never>?

    struct DevicePrompt: Equatable {
        var rowID: String
        var code: String
        var url: String
        var session: String
    }

    /// A sign-in waiting in a browser tab this app opened.
    var browser: BrowserPrompt?
    /// The code typed back into the panel, for a flow that ends on a page (Claude's does).
    var browserCode = ""

    struct BrowserPrompt: Equatable {
        var rowID: String
        var session: String
        var url: String
        var paste: Bool
        /// Claude is the one plan with a second way in: a token its CLI prints, for a Mac
        /// that cannot finish the browser flow.
        var setupToken: Bool
    }

    init(
        shelf: ConnShelf, open: String?, adding: Bool,
        api: PassyClient? = nil, prompt: BrowserPrompt? = nil,
        device: DevicePrompt? = nil, seeds: Bool = false
    ) {
        self.shelf = shelf
        self.openID = open
        self.formOpenID = adding ? open : nil
        // Example accounts are for a photograph, never for a running panel. A gateway that
        // is down or still binding used to leave this page listing connections that do not
        // exist — three "connected" plans that were a drawing.
        self.accounts = seeds ? Self.seededAccounts : []
        self.endpoints = seeds ? Self.seededEndpoints : []
        self.api = api
        // A capture cannot press Sign in, and the waiting state is the one worth looking at:
        // a browser sign-in that never finishes looks exactly like a dead button.
        self.browser = prompt
        self.device = device
    }

    // MARK: Rows

    func secondLine(for row: ConnRow) -> String {
        let accounts = accounts(for: row.id)
        let count = accounts.count
        let billing = row.auth == .custom
            ? "Custom endpoint"
            : (row.shelf == .subscriptions ? "Subscription" : "Per-usage")
        // A login sitting in a CLI on this machine but not connected here. It is the fact
        // worth saying on a closed row: the sign-in is already done, one press imports it.
        // A row can also have an account and still have nothing that works — a Codex key
        // whose secret went missing sat in front of a perfectly good `~/.codex/auth.json`
        // and said "needs its key", which reads as work rather than as an import.
        // Only on the subscriptions shelf: a login found on this Mac is a plan, and the
        // usage shelf's "OpenAI API" row shares its slug with the Codex plan. Saying "1
        // found" under an API key would promise a press that signs in something else.
        let healthyLogin = accounts.contains { $0.via == .login && !$0.needsKey }
        // A login this Mac already has counts as "found" only while it is not connected:
        // a row that wears the account and still advertises one found is the page counting
        // the same thing twice.
        let live = found[rowslug(row)]
        let pendingFound = live.map { candidate in
            !accounts.contains { $0.via == .login && (candidate.account.isEmpty || $0.label == candidate.account) }
        } ?? false
        if row.shelf == .subscriptions, pendingFound, count > 0 {
            return "\(billing) (\(count) connected, 1 found)"
        }
        if row.shelf == .subscriptions, pendingFound {
            return "\(billing) (1 found)"
        }
        _ = healthyLogin
        guard count > 0 else { return billing }
        // A connection whose key the gateway cannot read is not a count towards "connected".
        // It is the one line on the page that has to be acted on, so it gets the words.
        let broken = accounts.filter(\.needsKey).count
        if broken == count {
            return "\(billing) (needs its key)"
        }
        if broken > 0 {
            return "\(billing) (\(count - broken) connected, \(broken) needs its key)"
        }
        // A revoked login is the same kind of fact on a closed row: the account is listed and
        // the plan answers nothing until somebody signs in again. Saying the email here read
        // as a working connection.
        let expired = accounts.filter(\.needsLogin).count
        if expired == count, count > 0 {
            return "\(billing) (sign in)"
        }
        if expired > 0 {
            return "\(billing) (\(count - expired) connected, \(expired) to sign in)"
        }
        // The count, not the address. A closed row answers "is this done", and the address
        // is what the opened row is for: it was printed here instead of the count, so a
        // finished row and a row you could not finish read the same way from the outside.
        return "\(billing) (\(count) connected)"
    }

    /// A network failure in the words of the person reading it. `Client.Timeout exceeded
    /// while awaiting headers` is Go's sentence about Go's timers; the row has to say what
    /// happened and that it is worth pressing again.
    static func plain(_ message: String) -> String {
        let lowered = message.lowercased()
        if lowered.contains("deadline exceeded") || lowered.contains("timeout") {
            return "The sign-in server did not answer. Try again."
        }
        if lowered.contains("no such host") || lowered.contains("connection refused")
            || lowered.contains("network is unreachable") {
            return "This Mac could not reach the sign-in server."
        }
        return message
    }

    func accounts(for rowID: String) -> [ConnAccount] {
        accounts.filter { $0.rowID == rowID }
    }

    /// Connections set up on a shelf, which is the count the billing chip carries.
    ///
    /// It counted catalogue rows with at least one account, so two custom endpoints answered
    /// "1" under one Custom endpoint row: the chip said the page held one connection while the
    /// page held two. A person counts what they added, so this counts accounts.
    func connectedRows(in shelf: ConnShelf) -> Int {
        accounts.filter { $0.kind == shelf }.count
    }

    var connectedServices: Int {
        Self.traceServices.filter { !endpoints(for: $0).isEmpty }.count
    }

    /// The search sees the name, the billing word and the accounts — everything the row can
    /// print. The custom row is never filtered out: it is the way to add something this list
    /// has not thought of, which is exactly what you are typing when you need it.
    var visibleRows: [ConnRow] {
        let needle = query.trimmingCharacters(in: .whitespaces).lowercased()
        return Self.catalogue(for: shelf).filter { row in
            guard !needle.isEmpty else { return true }
            guard row.auth != .custom else { return true }
            let haystack = ([row.name, secondLine(for: row)]
                + accounts(for: row.id).map(\.label)).joined(separator: " ").lowercased()
            return haystack.contains(needle)
        }
    }

    var visibleServices: [TraceService] {
        let needle = query.trimmingCharacters(in: .whitespaces).lowercased()
        return Self.traceServices.filter { service in
            guard !needle.isEmpty else { return true }
            guard !service.blank else { return true }
            let haystack = ([service.name] + endpoints(for: service).map { "\($0.name) \($0.url)" })
                .joined(separator: " ").lowercased()
            return haystack.contains(needle)
        }
    }

    func endpoints(for service: TraceService) -> [ConnEndpoint] {
        endpoints.filter { $0.serviceID == service.id }
    }

    // MARK: The gateway

    /// What a row can actually do, in one table.
    ///
    /// The page names eight plans; the gateway can sign in four of them and take a key for
    /// seven vendors. The rest have no backend, and saying so here — once — is what keeps a
    /// row from offering a button that cannot work. When a flow lands on the gateway, this
    /// is the only line that changes.
    enum Backend: Equatable {
        /// A login imported from a CLI this machine already signed in, or the CLI's own
        /// browser sign-in when it has none.
        case login(String)
        /// A code typed into the provider's own page.
        case device(String)
        /// A plan token, pasted. The address is the gateway's, so there is nothing else
        /// to ask for: `GLM Coding Plan` is a token, not a login, and saying so is the
        /// difference between a form and a button that fails.
        case token(String)
        /// A metered API key, for a vendor whose address the gateway already presets.
        case key(String)
        case custom
        /// No flow on the gateway yet.
        case none

        var signsIn: Bool {
            switch self {
            case .login, .device: true
            case .token, .key, .custom, .none: false
            }
        }

        /// A plan token rather than a metered key: same field, different thing spent.
        var isPlanToken: Bool {
            if case .token = self { true } else { false }
        }

        /// Whether the row is finished by a value the person pastes.
        var pastes: Bool {
            switch self {
            case .token, .key: true
            case .login, .device, .custom, .none: false
            }
        }

        var slug: String? {
            switch self {
            case let .login(s), let .device(s), let .token(s), let .key(s): s
            case .custom, .none: nil
            }
        }
    }

    /// The one table that says what a row can do. Every slug here is one the gateway
    /// answers today — a plan it can import, a device login it holds, or a vendor address it
    /// presets — and every other row says so instead of offering a button.
    static func backend(for row: ConnRow) -> Backend {
        switch row.id {
        case "claude": .login("anthropic")
        case "openai": .login("openai")
        case "openai-api": .key("openai")
        case "anthropic-api": .key("anthropic")
        case "copilot": .device("copilot")
        case "antigravity": .login("antigravity")
        // Devin's page shows a code instead of redirecting to a port. The same login backend
        // drives it: the gateway starts the flow, the panel offers the paste field.
        case "devin": .login("devin")
        case "kimi": .device("moonshot")
        // Plans sold as a token rather than as a login. The gateway knows each address, so
        // the panel asks for the token and nothing else.
        case "glm": .token("zai")
        case "qwen": .token("qwen")
        // Subscription tokens, not logins: Command Code and Xiaomi sell a key that spends
        // from the plan, and neither has a browser sign-in to offer.
        case "trae": .token("trae")
        case "warp": .token("warp")
        case "minimax": .token("minimax")
        // Client-held tokens. None of these five has an OpenAI-shaped address, so the gateway
        // stores them as limits-only connections: the token reads the plan, nothing routes.
        case "cursor": .token("cursor")
        case "cline": .token("cline")
        case "trae": .token("trae")
        case "warp": .token("warp")
        case "kiro": .token("kiro")
        case "commandcode": .token("commandcode")
        case "opencode-go": .token("opencode-go")
        case "xiaomi": .token("xiaomi")
        // Metered keys, all with an address on the gateway's own list.
        case "passy": .key("passy")
        case "googlegemini": .key("google")
        case "vertex": .key("vertex")
        case "openrouter": .key("openrouter")
        case "deepseek": .key("deepseek")
        case "groq": .key("groq")
        case "nvidia": .key("nvidia")
        case "meta": .key("meta")
        case "mistral": .key("mistral")
        case "opencode": .key("opencode-zen")
        // xAI's API is the per-token product this row is under; its SuperGrok sign-in is a
        // different row the page does not have, so the address is carried here rather than
        // pretending a login exists where the row asks for a key.
        case "grok": .key("xai")
        case "custom-provider", "custom-usage": .custom
        default: .none
        }
    }

    /// The address a row needs when the gateway has none on file. Only xAI: every other
    /// preset the gateway carries is used as-is.
    static func baseURL(for slug: String) -> String? {
        slug == "xai" ? "https://api.x.ai/v1" : nil
    }

    /// Reads what is connected. Called when the page appears and after every change, so a
    /// row's count is the gateway's count: three seeds used to sit here claiming plans that
    /// were never signed in on this machine.
    /// The slug a probe's answer is filed under: the row's plan, not its shelf spelling.
    func rowslug(_ row: ConnRow) -> String {
        Self.backend(for: row).slug ?? row.id
    }

    /// The last answer this page received, kept on the model type rather than on the view.
    ///
    /// The panel builds a fresh model every time the tab is opened, so a page that reads from
    /// the gateway on appearance drew an empty list first and filled it a moment later: a page
    /// that looked like an install with no connections, on every visit, for as long as the
    /// round trip took. The cache is what the page draws while the fresh answer is on its way,
    /// and it is replaced the moment that answer lands.
    private static var cachedAccounts: [ConnAccount] = []
    private static var cachedFound: [String: FoundLogin] = [:]

    func refresh() async {
        guard let api else { return }
        if accounts.isEmpty, !Self.cachedAccounts.isEmpty {
            accounts = Self.cachedAccounts
            found = Self.cachedFound
            loaded = true
        }
        // The Traces shelf is not a provider list: it is the gateway's sink set, which the
        // exporter reads. Loaded first and separately, so a failing provider probe cannot
        // leave the shelf empty while spans are already going somewhere.
        if shelf == .traces, let sinks = try? await api.traceSinks() {
            applySinks(sinks)
            loaded = true
        }
        do {
            // A login that exists on this machine but is not connected here is worth saying
            // before the press: the row's own promise is that signing in is one press, and
            // an import is exactly that. Best effort — the panel is usable without it.
            if let logins = try? await api.subscriptionLogins() {
                var probe: [String: FoundLogin] = [:]
                for login in logins where login.connected != true && login.valid {
                    probe[login.provider] = FoundLogin(
                        account: login.account ?? "", plan: login.plan ?? ""
                    )
                }
                found = probe
            }
            let live = try await api.providers()
            accounts = live.compactMap { connection -> ConnAccount? in
                guard let rowID = Self.rowID(
                    for: connection.provider,
                    shelf: shelf,
                    oauth: connection.isOAuth
                ),
                      let row = Self.allRows.first(where: { $0.id == rowID }) else { return nil }
                // A row's accounts are the credentials its own form makes. A key-based
                // connection listed on a sign-in row read as a broken subscription: the
                // panel offered a browser and the account said it needed a key, and neither
                // could resolve the other. Those belong on the per-token row of the same
                // company, which is where the sign-in form is a key form.
                guard connection.isOAuth == (row.auth == .login) else { return nil }
                let account = connection.account ?? ""
                return ConnAccount(
                    id: connection.id,
                    rowID: rowID,
                    // The row's own list, not the one that happened to be open.
                    kind: row.shelf,
                    // A sign-in is an address, a key is a name you chose.
                    label: account.isEmpty ? connection.name : account,
                    via: connection.isOAuth ? .login : .key,
                    // "invalid" is a stored value that is not a key at all: the custom form's
                    // two boxes take a paste a tab apart, and an address in the key box used
                    // to be saved as a healthy connection.
                    needsKey: connection.keyState == "missing"
                        || connection.keyState == "refused"
                        || connection.keyState == "invalid",
                    needsLogin: connection.needsLogin ?? false,
                    mark: connection.kind,
                    nick: connection.nick ?? "",
                    base: connection.baseUrl ?? "",
                    noPrefix: connection.noPrefix ?? false
                )
            }
            loaded = true
            notice = nil
            Self.cachedAccounts = accounts
            Self.cachedFound = found
        } catch {
            notice = Self.sentence(for: error)
        }
    }

    /// The row a stored connection belongs under, by the slug the gateway keeps. A slug the
    /// page has no row for is left out rather than filed under the wrong plan.
    /// `oauth` decides the row for the slugs that exist on both lists: a pasted key is
    /// per-usage wherever it was added from, which is why a custom endpoint added while the
    /// Subscriptions shelf was open used to stay on the subscriptions list for ever.
    static func rowID(for slug: String, shelf: ConnShelf, oauth: Bool = false) -> String? {
        switch slug {
        // One slug, two products: the plan is sold as a sign-in and the API as a key, so the
        // same account slug belongs on a different row depending on which list is being read.
        case "anthropic": shelf == .usage ? "anthropic-api" : "claude"
        case "openai": shelf == .usage ? "openai-api" : "openai"
        case "copilot": "copilot"
        case "antigravity": "antigravity"
        case "moonshot", "kimi": "kimi"
        case "google", "gemini": "googlegemini"
        case "xai", "grok": "grok"
        case "zai": "glm"
        case "qwen": "qwen"
        // OpenCode's two products: the Go token plan is sold on the sign-in list, the Zen
        // key on the usage list. Filing both under one row hid whichever the page was not
        // showing, which reads as a connection that did not save.
        case "opencode-zen": "opencode"
        // The Go plan is a pasted token, not a login, so it belongs on its own row whatever
        // list is open. Mapping it to the Zen row on the usage list meant a Go key was shown
        // as "OpenCode Zen" while the connection is named for Go, and the row that says what
        // the plan is could not show it at all.
        case "opencode-go": "opencode-go"
        // Command Code sells one thing: a plan token. It belongs on the sign-in list only,
        // like the other token plans below. It used to switch rows per shelf, and since the
        // connection is a key rather than a login it matched both rows, so one connection
        // was counted on both lists.
        case "commandcode": "commandcode"
        // The token plans. One row each, on the sign-in list, because the plan is what the
        // vendor sells; without this they saved and then appeared on neither list. Xiaomi
        // was missing from this list entirely, so its token saved and matched no row at all.
        case "minimax", "cursor", "cline", "trae", "warp", "kiro", "xiaomi":
            shelf == .usage ? nil : slug
        case "openrouter", "deepseek", "groq", "nvidia", "meta", "mistral": slug
        // A custom endpoint has one row per list, and the gateway does not say which list it
        // was added from, so it goes back where this page is looking.
        case "custom": oauth && shelf != .usage ? "custom-provider" : "custom-usage"
        default: nil
        }
    }

    /// Signs a plan in. The gateway picks the route: an import when the CLI is already
    /// signed in, the CLI's own browser sign-in when it is not, a device code when the
    /// provider only offers one.
    /// `replace` signs this row's own login in again rather than adding a second account to
    /// it: the gateway then reuses the connection that could not answer.
    func signIn(row: ConnRow, replace: Bool = false) async {
        guard let api, busyRow == nil else { return }
        notice = nil
        busyRow = row.id
        defer { busyRow = nil }
        do {
            switch Self.backend(for: row) {
            case let .login(slug):
                // A row that already has an account is asking for a second one: importing
                // the login this Mac already has would refresh the first connection and
                // look like the press did nothing.
                let another = replace ? false : !accounts(for: row.id).isEmpty
                switch try await api.beginLogin(provider: slug, another: another) {
                case .imported:
                    await refresh()
                    onChanged()
                case let .browser(start):
                    // The tab is opened here, once. The session is what the panel polls, and
                    // it is the gateway's: closing this view does not cancel the sign-in.
                    browser = BrowserPrompt(
                        rowID: row.id,
                        session: start.session,
                        url: start.authorizeURL,
                        paste: start.paste ?? false,
                        setupToken: row.id == "claude"
                    )
                    browserCode = ""
                    if let link = URL(string: start.authorizeURL) {
                        NSWorkspace.shared.open(link)
                    }
                    pollBrowser(api: api)
                case let .device(start):
                    // A plan whose sign-in is a code: the browser start above is the wrong shape
                    // for it, so draw the code instead of failing the press.
                    device = DevicePrompt(
                        rowID: row.id,
                        code: start.userCode,
                        url: start.verifyURL,
                        session: start.session
                    )
                    NSPasteboard.general.clearContents()
                    NSPasteboard.general.setString(start.userCode, forType: .string)
                    if let link = URL(string: start.verifyURL) {
                        NSWorkspace.shared.open(link)
                    }
                    poll(api: api)
                }
            case let .device(slug):
                let start = try await api.startDeviceSignIn(provider: slug)
                device = DevicePrompt(
                    rowID: row.id,
                    code: start.userCode,
                    url: start.verifyURL,
                    session: start.session
                )
                // The page opens and the code is on the pasteboard, which is what `gh auth
                // login` does for the same flow. Printing a code and waiting made this the
                // one sign-in in the panel that hands the work back to the person.
                NSPasteboard.general.clearContents()
                NSPasteboard.general.setString(start.userCode, forType: .string)
                if let link = URL(string: start.verifyURL) {
                    NSWorkspace.shared.open(link)
                }
                poll(api: api)
            case .token, .key, .custom, .none:
                break
            }
        } catch {
            notice = Self.sentence(for: error)
        }
    }

    /// Watches a device sign-in until it lands, so the panel can say it finished without
    /// being asked again.
    private func poll(api: PassyClient) {
        polling?.cancel()
        guard let session = device?.session else { return }
        polling = Task { [weak self] in
            while !Task.isCancelled {
                try? await Task.sleep(nanoseconds: 3_000_000_000)
                guard !Task.isCancelled, let self else { return }
                let answer: PassyClient.BrowserPoll
                do {
                    answer = try await api.pollDeviceSignIn(session: session)
                } catch {
                    if case HTTP.Failure.http(404, _) = error {
                        self.notice = Self.sentence(for: error)
                        self.device = nil
                        return
                    }
                    continue
                }
                switch answer.status {
                case "done":
                    self.device = nil
                    self.formOpenID = nil
                    await self.refresh()
                    self.onChanged()
                    return
                case "error", "cancelled":
                    self.notice = Self.plain(answer.message ?? "That sign-in did not finish.")
                    self.device = nil
                    return
                default:
                    continue
                }
            }
        }
    }

    /// Watches the browser sign-in until the gateway says it landed. Same shape as the device
    /// poll, faster, because the answer can arrive a second after the tab opens.
    private func pollBrowser(api: PassyClient) {
        polling?.cancel()
        guard let session = browser?.session else { return }
        polling = Task { [weak self] in
            while !Task.isCancelled {
                try? await Task.sleep(nanoseconds: 2_000_000_000)
                guard !Task.isCancelled, let self else { return }
                let answer: PassyClient.BrowserPoll
                do {
                    answer = try await api.pollBrowserSignIn(session: session)
                } catch {
                    // A gateway that restarted (or a session that timed out) has no such
                    // sign-in, and retrying a 404 every two seconds forever leaves the row
                    // spinning while the browser tab it opened lands on a closed port.
                    if case HTTP.Failure.http(404, _) = error {
                        self.notice = Self.sentence(for: error)
                        self.browser = nil
                        return
                    }
                    continue
                }
                switch answer.status {
                case "done":
                    self.browser = nil
                    self.browserCode = ""
                    self.formOpenID = nil
                    await self.refresh()
                    self.onChanged()
                    return
                case "error", "cancelled":
                    self.notice = Self.plain(answer.message ?? "That sign-in did not finish.")
                    self.browser = nil
                    return
                default:
                    continue
                }
            }
        }
    }

    /// Finishes a browser sign-in with the code its page showed. A refusal leaves the
    /// session open: the tab is still valid, and typing the code again is the fix.
    func submitBrowserCode(_ code: String) async {
        guard let api, let browser else { return }
        notice = nil
        do {
            let answer = try await api.submitBrowserCode(session: browser.session, code: code)
            guard answer.status == "done" else {
                notice = answer.message
                return
            }
            polling?.cancel()
            self.browser = nil
            self.browserCode = ""
            self.formOpenID = nil
            await refresh()
            onChanged()
        } catch {
            notice = Self.sentence(for: error)
        }
    }

    /// Stores a pasted setup token instead of finishing the browser flow.
    ///
    /// The browser session is cancelled first: it holds the callback port, and leaving it
    /// listening after the token landed would show a second, working sign-in for a
    /// connection that is already signed in.
    func submitSetupToken(_ token: String) async {
        guard let api else { return }
        let trimmed = token.trimmingCharacters(in: .whitespaces)
        guard !trimmed.isEmpty else { return }
        notice = nil
        do {
            let answer = try await api.submitSetupToken(provider: "claude", token: trimmed)
            guard answer.status == "done" else {
                notice = answer.message
                return
            }
            if let session = browser?.session {
                try? await api.cancelBrowserSignIn(session: session)
            }
            polling?.cancel()
            browser = nil
            browserCode = ""
            formOpenID = nil
            await refresh()
            onChanged()
        } catch {
            notice = Self.sentence(for: error)
        }
    }

    func cancelBrowserSignIn() async {
        polling?.cancel()
        guard let api, let browser else {
            self.browser = nil
            return
        }
        self.browser = nil
        self.browserCode = ""
        try? await api.cancelBrowserSignIn(session: browser.session)
    }

    func cancelDeviceSignIn() async {
        polling?.cancel()
        guard let api, let device else {
            self.device = nil
            return
        }
        self.device = nil
        try? await api.cancelDeviceSignIn(session: device.session)
    }

    /// Takes a pasted credential — a plan token or a metered key. The gateway already knows
    /// the vendor's address, so the only field is the value itself.
    func addToken(row: ConnRow, name: String, token: String) async {
        guard let api else {
            // A page with no client used to draw the connection itself, which was a row the
            // gateway had never heard of: it said "connected", and the next press made the
            // real one, so the first attempt looked like it failed and the second like it
            // worked. A press before the gateway answers says so instead.
            notice = Self.noGateway
            return
        }
        guard !Self.isAddress(token) else {
            notice = "That is an address, not a key. Paste the key itself."
            return
        }
        guard let slug = Self.backend(for: row).slug, !token.isEmpty else { return }
        notice = nil
        busyRow = row.id
        defer { busyRow = nil }
        do {
            // A key for a vendor that already has a connection is a replacement, not a second
            // connection. Adding one made a new id, so the dead connection stayed behind and
            // the new one was in no card: the cards that spent through it went quiet with no
            // way to see why. The gateway has had a route that puts a secret back under an
            // existing connection for a while; this is the screen that should have been
            // using it.
            if let broken = accounts.first(where: {
                $0.rowID == row.id && $0.via == .key && $0.needsKey
            }) {
                try await api.restoreProviderKey(id: broken.id, token: token)
                await refresh()
                formOpenID = nil
                onChanged()
                return
            }
            let saved = try await api.addProvider(
                PassyClient.NewProvider(
                    provider: slug,
                    token: token,
                    name: name.isEmpty ? nil : name,
                    baseUrl: Self.baseURL(for: slug),
                    kind: nil
                )
            )
            await refresh()
            formOpenID = nil
            onChanged()
            if let checked = saved.checked, !checked.ok, let said = checked.message {
                // After the refresh, which clears the notice: this one is about the row that
                // is now on the page, not about the form that just closed.
                notice = "Saved, but \(said)."
            }
        } catch {
            notice = Self.sentence(for: error)
        }
    }

    /// Adds an endpoint the catalogue has no vendor for: an address, a token, and the way it
    /// speaks. The only row that has to ask for all three.
    func addCustom(row: ConnRow, name: String, url: String, token: String, wire: WireFormat) async {
        guard let api else {
            notice = Self.noGateway
            return
        }
        guard !Self.isAddress(token) else {
            notice = "That is an address, not a key. The address goes in the field above, the key here."
            return
        }
        notice = nil
        busyRow = row.id
        defer { busyRow = nil }
        do {
            let saved = try await api.addProvider(
                PassyClient.NewProvider(
                    provider: "custom",
                    token: token,
                    name: name.isEmpty ? nil : name,
                    baseUrl: url,
                    kind: nil
                )
            )
            await refresh()
            formOpenID = nil
            onChanged()
            if let checked = saved.checked, !checked.ok, let said = checked.message {
                notice = "Saved, but \(said)."
            }
        } catch {
            notice = Self.sentence(for: error)
        }
    }

    /// Drops a connection at the gateway. Until the page has read the gateway its accounts
    /// are the design's own example, so there is nothing behind them to remove.
    func disconnect(_ id: String) async {
        guard let api, loaded else {
            removeAccount(id)
            return
        }
        try? await api.removeProvider(id)
        await refresh()
        onChanged()
    }

    /// Said when a press arrives before the page has a client. Short, and it says what to do.
    static let noGateway = "The gateway has not answered yet. Try again in a moment."

    /// A URL typed into a key field. The two boxes are one tab apart and both take a paste,
    /// and the create used to accept it: the row was saved, the endpoint answered 401 on
    /// every call, and nothing on the page said why. It is refused here, naming the box.
    static func isAddress(_ text: String) -> Bool {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        return trimmed.contains("://") || trimmed.hasPrefix("http")
    }

    /// An error as the panel can print it: the gateway writes `{"error":{"message":…}}`, and
    /// `HTTP.Failure` already lifts that sentence out.
    static func sentence(for error: Error) -> String {
        (error as? LocalizedError)?.errorDescription ?? "The gateway refused that."
    }

    // MARK: Actions

    /// One row open at a time, and a change of list closes it: the panel belongs to the row
    /// you opened, and the row is gone from the new list.
    func change(_ shelf: ConnShelf) {
        guard shelf != self.shelf else { return }
        self.shelf = shelf
        query = ""
        openID = nil
        formOpenID = nil
        scrollTarget = nil
    }

    func toggle(_ id: String) {
        if openID == id {
            openID = nil
            formOpenID = nil
        } else {
            openID = id
            formOpenID = nil
        }
        scrollTarget = nil
    }

    /// The header's plus opens the Custom row — the row that exists to add something this
    /// list has not thought of — with its form already showing.
    func add() {
        query = ""
        let id = shelf == .traces ? "custom" : (shelf == .subscriptions ? "custom-provider" : "custom-usage")
        openID = id
        formOpenID = id
        scrollTarget = id
    }

    /// A form opened from a row's own press has to be brought into view: the fields are the
    /// point of the press, and on a long list they opened below the fold, so the row looked
    /// like it had done nothing. The header's plus already scrolled its row into place.
    func openForm(_ id: String) {
        formOpenID = id
        scrollTarget = id
    }


    /// Disconnecting is immediate and unconfirmed here, as in the prototype. Unlike the
    /// prototype, `docs/connections.md` §7.6 is right that this needs a confirmation before
    /// it drops a credential an agent is using — that is the wiring this page is waiting for,
    /// and it belongs with the Keychain work rather than with the layout.
    func removeAccount(_ id: String) {
        accounts.removeAll { $0.id == id }
    }

    /// Renames the connection, and its handle with it when one was given.
    ///
    /// The write goes to the gateway, which is the document of record: this used to move a
    /// string in the page's own array, so the row said the new name until the next read put
    /// the old one back. The handle travels with the name because it is stored beside it,
    /// and an agent config naming `claude/...` has to keep working across a rename.
    /// Puts a fresh secret under a connection the vendor is refusing.
    ///
    /// The same route the Add key form uses: the gateway keeps the connection, its card and
    /// its spend, and only the secret changes. Nothing is added, so nothing is left behind.
    func restoreKey(_ id: String, token: String) async {
        guard let api else { return }
        notice = nil
        busyRow = id
        defer { busyRow = nil }
        do {
            try await api.restoreProviderKey(id: id, token: token)
            await refresh()
            onChanged()
        } catch {
            notice = Self.sentence(for: error)
        }
    }

    /// Moves one connection to another address, keeping everything else about it.
    ///
    /// Best effort in the panel's own words: the gateway probes the new address while it
    /// saves, so the page can quote what it answered instead of claiming the edit worked.
    func changeBaseURL(_ id: String, to url: String) async {
        guard let api else { return }
        notice = nil
        busyRow = id
        defer { busyRow = nil }
        do {
            let said = try await api.setProviderBaseURL(id: id, baseURL: url)
            await refresh()
            onChanged()
            if let said { notice = said }
        } catch {
            notice = Self.sentence(for: error)
        }
    }

    func renameAccount(_ id: String, to name: String, handle: String = "", clearsHandle: Bool = false) {
        guard let index = accounts.firstIndex(where: { $0.id == id }) else { return }
        accounts[index].label = name
        if !handle.isEmpty {
            accounts[index].nick = handle
            accounts[index].noPrefix = false
        } else if clearsHandle {
            // Emptied on purpose: the ids keep the vendor's own spelling from now on.
            accounts[index].nick = ""
            accounts[index].noPrefix = true
        }
        guard let api else { return }
        let nick: String? = handle.isEmpty ? nil : handle
        Task {
            do {
                try await api.renameProvider(id, name: name, nick: nick, noPrefix: clearsHandle)
                onChanged()
            } catch {
                notice = Self.sentence(for: error)
            }
        }
    }

    /// Adding a collector is a write to the gateway's own document, not a row in this
    /// page's memory. It used to append to an array nothing read: the row said "connected"
    /// and the exporter had never heard of the endpoint.
    func addEndpoint(service: TraceService, name: String, url: String, key: String) {
        let endpoint = ConnEndpoint(
            id: "sink-\(UUID().uuidString.prefix(8))",
            serviceID: service.id,
            name: name.isEmpty ? service.name : name,
            url: url,
            key: key
        )
        endpoints.append(endpoint)
        saveSinks(keys: [endpoint.id: key])
    }

    func updateEndpoint(_ endpoint: ConnEndpoint) {
        guard let index = endpoints.firstIndex(where: { $0.id == endpoint.id }) else { return }
        endpoints[index] = endpoint
        saveSinks(keys: endpoint.key.isEmpty ? [:] : [endpoint.id: endpoint.key])
    }

    func removeEndpoint(_ id: String) {
        endpoints.removeAll { $0.id == id }
        saveSinks(keys: [:])
    }

    /// Sends one test span to a collector and reports what the gateway said.
    func testEndpoint(_ id: String) async -> String {
        guard let api else { return "The gateway is not running." }
        do {
            let result = try await api.testTraceSink(id)
            return result.delivered ? "Delivered to \(result.endpoint)" : "Not delivered."
        } catch {
            return error.localizedDescription
        }
    }

    /// Writes the whole shelf to the gateway, which is where the exporter reads it.
    private func saveSinks(keys: [String: String]) {
        guard let api else { return }
        let sinks = endpoints.map { endpoint in
            PassyClient.TraceSink(
                id: endpoint.id,
                name: endpoint.name,
                endpoint: endpoint.url,
                project: nil,
                enabled: true,
                service: endpoint.serviceID,
                cards: nil,
                hasKey: endpoint.key.isEmpty ? nil : true
            )
        }
        Task { @MainActor in
            do {
                let saved = try await api.saveTraceSinks(sinks, keys: keys)
                applySinks(saved)
                notice = nil
                onChanged()
            } catch {
                notice = error.localizedDescription
            }
        }
    }

    /// The gateway's own list, so the page shows what will actually receive spans.
    func applySinks(_ sinks: [PassyClient.TraceSink]) {
        endpoints = sinks.map { sink in
            ConnEndpoint(
                id: sink.id,
                serviceID: sink.service ?? Self.serviceFor(sink),
                name: sink.name,
                url: sink.endpoint,
                key: ""
            )
        }
    }

    /// A sink written before the service was stored: grouped by what the endpoint is, so an
    /// old Laminar document still lands on the Laminar row.
    static func serviceFor(_ sink: PassyClient.TraceSink) -> String {
        let endpoint = sink.endpoint.lowercased()
        if endpoint.contains("lmnr") || endpoint.contains("laminar") { return "laminar" }
        if endpoint.contains("langwatch") { return "langwatch" }
        return "custom"
    }

    // MARK: Catalogue

    static func catalogue(for shelf: ConnShelf) -> [ConnRow] {
        switch shelf {
        case .subscriptions: subscriptions
        case .usage: usage
        case .traces: []
        }
    }

    /// The subscription list, in the order the design draws it. `Custom provider` is last
    /// because it is the way to add something this list has not thought of.
    /// Both lists, for the facts that are true of a row wherever it is drawn.
    nonisolated static let allRows: [ConnRow] = subscriptions + usage

    nonisolated static let subscriptions: [ConnRow] = [
        ConnRow(id: "claude", name: "Claude Code", shortName: "Claude", mark: "claude", auth: .login, shelf: .subscriptions, biller: "Anthropic"),
        ConnRow(id: "openai", name: "Codex", shortName: "Codex", mark: "openai", auth: .login, shelf: .subscriptions, biller: "OpenAI"),
        ConnRow(id: "copilot", name: "GitHub Copilot", shortName: "GitHub Copilot", mark: "copilot", auth: .login, shelf: .subscriptions, biller: "GitHub"),
        // A Google plan rather than a Gemini key: the row above it in the per-usage list is
        // the paid API, this one is the subscription whose consent page the gateway drives.
        ConnRow(id: "antigravity", name: "Google Antigravity", shortName: "Antigravity", mark: "antigravity", auth: .login, shelf: .subscriptions, biller: "Google"),
        // Coding tools whose plan is spent through a token rather than a browser consent.
        // Each one is a credential the vendor issues from its own account page, so the row asks
        // for the token and nothing else, the same shape as Command Code.
        ConnRow(id: "cursor", name: "Cursor", shortName: "Cursor", mark: "cursor", auth: .key, shelf: .subscriptions, biller: "Anysphere"),
        ConnRow(id: "cline", name: "Cline", shortName: "Cline", mark: "cline", auth: .key, shelf: .subscriptions, biller: "Cline"),
        ConnRow(id: "trae", name: "Trae", shortName: "Trae", mark: "trae", auth: .key, shelf: .subscriptions, biller: "ByteDance"),
        ConnRow(id: "warp", name: "Warp", shortName: "Warp", mark: "warp", auth: .key, shelf: .subscriptions, biller: "Warp"),
        ConnRow(id: "kiro", name: "Kiro", shortName: "Kiro", mark: "kiro", auth: .key, shelf: .subscriptions, biller: "AWS"),
        ConnRow(id: "devin", name: "Devin", shortName: "Devin", mark: "devin", auth: .login, shelf: .subscriptions, biller: "Cognition"),
        // A service account, not a seat: the pasted file is minted into a bearer on each request.
        ConnRow(id: "vertex", name: "Vertex", shortName: "Vertex", mark: "google", auth: .key, shelf: .usage, biller: "Google"),
        ConnRow(id: "minimax", name: "MiniMax", shortName: "MiniMax", mark: "minimax", auth: .key, shelf: .subscriptions, biller: "MiniMax"),
        // Kiro is AWS's agent IDE. Its mark is missing from the bundle, so the row wears the
        // letter tile rather than artwork nobody has.
        // A key, not a browser sign-in. The row asked for a login the vendor has no page for,
        // so a pasted token was written to a sign-in row and the connection then matched no
        // form, which is why it read as "added" and behaved as missing.
        ConnRow(id: "commandcode", name: "Command Code", shortName: "Command Code", mark: "commandcode", auth: .key, shelf: .subscriptions, biller: "Command Code"),
        // A monthly plan that issues a key rather than a browser session, the same shape as
        // Command Code. It was only reachable as a custom endpoint, which meant the plan a
        // person pays for was listed under "Custom provider" with an address they had to know.
        ConnRow(id: "opencode-go", name: "OpenCode Go", shortName: "OpenCode", mark: "opencode", auth: .key, shelf: .subscriptions, biller: "OpenCode"),
        ConnRow(id: "glm", name: "GLM Coding Plan", shortName: "GLM", mark: "zhipu", auth: .key, shelf: .subscriptions, biller: "Z.ai"),
        ConnRow(id: "kimi", name: "Kimi Coding Plan", shortName: "Kimi", mark: "kimi", auth: .login, shelf: .subscriptions, biller: "Moonshot"),
        ConnRow(id: "qwen", name: "Qwen Token Plan", shortName: "Qwen", mark: "qwen", auth: .key, shelf: .subscriptions, biller: "Alibaba"),
        ConnRow(id: "xiaomi", name: "Xiaomi MiMo Token Plan", shortName: "Xiaomi", mark: "xiaomi", auth: .key, shelf: .subscriptions, biller: "Xiaomi"),
        ConnRow(id: "custom-provider", name: "Custom provider", shortName: "Custom", mark: "custom", auth: .custom, shelf: .subscriptions, biller: "you"),
    ]

    /// The pay-as-you-go list. `Google Gemini` and `Grok` are named for the model family, so
    /// their bills come from Google and xAI.
    nonisolated static let usage: [ConnRow] = [
        // Our own gateway, first on the shelf: it is the one key that needs nothing else
        // installed, and it speaks both dialects an agent might send.
        ConnRow(id: "passy", name: "Passy", shortName: "Passy", mark: "notch", auth: .key, shelf: .usage, biller: "Passy"),
        ConnRow(id: "googlegemini", name: "Google Gemini", shortName: "Gemini", mark: "gemini", auth: .key, shelf: .usage, biller: "Google"),
        ConnRow(id: "grok", name: "Grok", shortName: "Grok", mark: "grok", auth: .key, shelf: .usage, biller: "xAI"),
        ConnRow(id: "openrouter", name: "OpenRouter", shortName: "OpenRouter", mark: "openrouter", auth: .key, shelf: .usage, biller: "OpenRouter"),
        ConnRow(id: "deepseek", name: "DeepSeek", shortName: "DeepSeek", mark: "deepseek", auth: .key, shelf: .usage, biller: "DeepSeek"),
        ConnRow(id: "groq", name: "Groq", shortName: "Groq", mark: "groq", auth: .key, shelf: .usage, biller: "Groq"),
        ConnRow(id: "nvidia", name: "NVIDIA", shortName: "NVIDIA", mark: "nvidia", auth: .key, shelf: .usage, biller: "NVIDIA"),
        ConnRow(id: "meta", name: "Meta", shortName: "Meta", mark: "meta", auth: .key, shelf: .usage, biller: "Meta"),
        ConnRow(id: "mistral", name: "Mistral", shortName: "Mistral", mark: "mistral", auth: .key, shelf: .usage, biller: "Mistral"),
        ConnRow(id: "opencode", name: "OpenCode Zen", shortName: "OpenCode", mark: "opencode", auth: .key, shelf: .usage, biller: "OpenCode"),
        // The same two companies as the sign-ins above, billed per token. They are separate
        // rows because they are separate products: an OpenAI API key is not a ChatGPT plan,
        // and listing one under the other made a key-based connection read as a subscription
        // that had lost its key.
        ConnRow(id: "openai-api", name: "OpenAI API", shortName: "OpenAI", mark: "openai", auth: .key, shelf: .usage, biller: "OpenAI"),
        ConnRow(id: "anthropic-api", name: "Claude API", shortName: "Claude", mark: "claude", auth: .key, shelf: .usage, biller: "Anthropic"),
        ConnRow(id: "custom-usage", name: "Custom provider", shortName: "Custom", mark: "custom", auth: .custom, shelf: .usage, biller: "you"),
    ]

    /// No Local row, deliberately: `localhost` is not a service you route to, it is this
    /// app's own server — it always exists, its port is set on Settings, and it forwards to
    /// everything below, so it cannot be a peer of them.
    nonisolated static let traceServices: [TraceService] = [
        TraceService(id: "laminar", name: "Laminar", url: "https://api.lmnr.ai/v1/traces", keyHint: "Project API key"),
        TraceService(id: "langfuse", name: "Langfuse", url: "https://cloud.langfuse.com/api/public/otel/v1/traces", keyHint: "Basic base64(pk-lf…:sk-lf…)"),
        TraceService(id: "langsmith", name: "LangSmith", url: "https://api.smith.langchain.com/otel/v1/traces", keyHint: "lsv2_…"),
        // The OTLP endpoint answers 401 without a key, which is how a collector that exists
        // looks: the URL is right and the credential is the only missing thing.
        TraceService(id: "langwatch", name: "LangWatch", url: "https://app.langwatch.ai/api/otel/v1/traces", keyHint: "LangWatch API key"),
        TraceService(id: "custom", name: "Custom trace", url: "", keyHint: "", blank: true),
    ]

    /// Three accounts, so both lists open populated: one row per type with an account, which
    /// is what makes the green count visible without clicking through a flow.
    static var seededAccounts: [ConnAccount] {
        guard Sample.enabled else { return [] }
        return [
            ConnAccount(id: "claude", rowID: "claude", kind: .subscriptions, label: "you@example.com", via: .login),
            ConnAccount(id: "openai", rowID: "openai", kind: .subscriptions, label: "you@example.com", via: .login),
            ConnAccount(id: "commandcode", rowID: "commandcode", kind: .subscriptions, label: "you@example.com", via: .key),
            ConnAccount(
                id: "usage1", rowID: "custom-usage", kind: .usage, label: "usage api", via: .key,
                base: "https://api.example.com/v1"
            ),
        ]
    }

    static var seededEndpoints: [ConnEndpoint] {
        guard Sample.enabled else { return [] }
        return [
            ConnEndpoint(id: "t1", serviceID: "laminar", name: "Laminar", url: "https://api.example.com", key: ""),
        ]
    }

    /// The colour of a vendor's letter tile, from the prototype's own table.
    static func tileColour(_ mark: String) -> Color {
        switch mark {
        case "glm": Color(hex: 0x3859FF)
        case "grok": Color(hex: 0x0A0A0A)
        case "groq": Color(hex: 0xF55036)
        case "custom": Color(hex: 0x6B6B6B)
        default: Color(hex: 0x0A0A0A)
        }
    }

    /// A bitmap mark from the bundle, for the one logo that is a PNG rather than a path.
    /// The one mark that ships as a bitmap (Langfuse's braid). Its own red-and-blue is
    /// exactly what a trace list does not print, so the pixels are painted here rather than
    /// left to `.renderingMode(.template)`, which disagrees between a capture and a window.
    @MainActor private static var bitmaps: [String: NSImage] = [:]

    @MainActor
    static func bitmap(_ name: String, tint: NSColor? = nil) -> NSImage? {
        let key = name + "|" + (tint.map(String.init(describing:)) ?? "own")
        if let cached = bitmaps[key] { return cached }
        guard let url = Bundle.main.url(forResource: name, withExtension: "png", subdirectory: "Logos"),
              let base = NSImage(contentsOf: url) else { return nil }
        let image: NSImage
        if let tint {
            image = NSImage(size: base.size, flipped: false) { rect in
                tint.set()
                rect.fill()
                base.draw(in: rect, from: .zero, operation: .destinationIn, fraction: 1)
                return true
            }
        } else {
            image = base
        }
        bitmaps[key] = image
        return image
    }
}
