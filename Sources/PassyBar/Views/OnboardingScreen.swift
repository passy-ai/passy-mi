import SwiftUI

/// Get started: the provider catalogue, one row per thing Passy can connect.
///
/// The page is a list, not a wizard: nothing moves when a row is opened, the fields appear
/// under it, and the row stays where it was. That is why the list is one scrollable column
/// with no navigation — a flow that re-renders itself per step makes the reader lose the
/// place they were reading.
struct GetStartedScreen: View {
    @Environment(\.passyTheme) private var theme
    @Bindable var model: OnboardingModel
    var onContinue: () -> Void
    /// Forced hover, for a capture: a pointer state that a still frame cannot produce.
    var hovered: String?
    /// The local gateway. A connection that only exists in this view is not a connection: the
    /// row writes through here, and the panel reads the result back.
    var api: PassyClient?
    /// What to re-read after one lands: providers for this page, cards for the next.
    var onConnected: () async -> Void = {}

    var body: some View {
        VStack(spacing: 0) {
            Text("Get started")
                // 24 and centred: the flow's own heading, since there is no panel title above
                // it. `leading-none` in the design, so the line box is the type size.
                .font(.system(size: 24))
                .foregroundStyle(PageStyle.ink(theme))
                .frame(maxWidth: .infinity)
                .padding(.horizontal, 20)

            Text("By adding your providers and subscriptions.")
                .font(.system(size: 11.5))
                .foregroundStyle(PageStyle.muted(theme))
                .frame(maxWidth: .infinity)
                .padding(.top, 10)
                .padding(.horizontal, 20)

            search
                .padding(.top, 16)
                .padding(.horizontal, 20)

            // The scroller runs to the panel's edges and the rows pull themselves back to
            // the gutter: an overflow container clips at its padding box, so a scroller
            // inset by 20 would shave the rows' 8pt hover bleed off on both sides. The text
            // does not move; only the boundary it may reach does.
            ScrollViewReader { proxy in
                ScrollView(.vertical) {
                    LazyVStack(spacing: 0) {
                        ForEach(Array(model.shown.enumerated()), id: \.element.id) { index, row in
                            ProviderListRow(
                                model: model,
                                row: row,
                                last: index == model.shown.count - 1,
                                hovered: hovered == row.key,
                                api: api,
                                onConnected: onConnected
                            )
                            .id(row.key)
                        }

                        if model.shown.isEmpty {
                            // A search that finds nothing is exactly the moment a person
                            // believes their provider is not supported, so the row that can
                            // connect anything stays, with the search's answer above it.
                            Text("No provider matches “\(model.trimmedQuery)”")
                                .font(.system(size: 10))
                                .foregroundStyle(PageStyle.muted(theme))
                                .frame(maxWidth: .infinity)
                                .padding(.top, 18)
                                .padding(.bottom, 10)

                            if let custom = model.customRow {
                                ProviderListRow(
                                    model: model,
                                    row: custom,
                                    last: true,
                                    hovered: hovered == custom.key,
                                    api: api,
                                    onConnected: onConnected
                                )
                                .id(custom.key)
                            }
                        }
                    }
                    .padding(.bottom, 6)
                }
                .scrollIndicators(.never)
                // The list is taller than the window, and a row sliced in half by the fold
                // reads as a broken list rather than as one that continues. A short fade at
                // the edge is the panel saying "there is more below" without a scrollbar in a
                // page that has none anywhere else.
                .mask(
                    VStack(spacing: 0) {
                        Rectangle()
                        LinearGradient(
                            colors: [.black, .black.opacity(0)],
                            startPoint: .top,
                            endPoint: .bottom
                        )
                        .frame(height: 18)
                    }
                )
                // A row near the foot of the list opens its fields *below* itself, where
                // there is no room for them: the form has to come into view or the row looks
                // like it did nothing.
                .onChange(of: model.editing) { _, key in
                    guard let key else { return }
                    withAnimation(.easeOut(duration: 0.18)) {
                        proxy.scrollTo(key, anchor: .top)
                    }
                }
                .onAppear {
                    if let key = model.editing { proxy.scrollTo(key, anchor: .top) }
                }
            }
            .padding(.top, 4)

            footer
                .padding(.horizontal, 20)
        }
    }

    /// 36 tall with a 14pt magnifier inside the well: the flow's search has its own row,
    /// because on a list of seventeen the field is how you find anything at all.
    private var search: some View {
        HStack(spacing: 8) {
            PageGlyph(symbol: "magnifyingglass", size: 14, weight: .bold)
                .foregroundStyle(PageStyle.ink(theme).opacity(model.query.isEmpty ? 0.4 : 0.6))

            TextField(
                "",
                text: $model.query,
                prompt: Text("Search providers")
                    .foregroundStyle(PageStyle.ink(theme).opacity(0.4))
            )
            .textFieldStyle(.plain)
            .font(.system(size: 13))
            .foregroundStyle(PageStyle.ink(theme))

            // The design's field has no clear button, and a query typed into it would have no
            // way back out without the keyboard — the other pages' searches all carry one.
            if !model.query.isEmpty {
                Button { model.query = "" } label: {
                    PageGlyph(symbol: "xmark.circle.fill", size: 10)
                        .foregroundStyle(PageStyle.ink(theme).opacity(0.35))
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .help("Clear search")
            }

        }
        .padding(.horizontal, 10)
        .frame(height: 36)
        .background(PageStyle.fill(theme), in: RoundedRectangle(cornerRadius: 10, style: .continuous))
        .overlay {
            RoundedRectangle(cornerRadius: 10, style: .continuous)
                .strokeBorder(PageStyle.rule(theme), lineWidth: 0.5)
        }
    }

    /// The way on. Enabled once a row has actually finished adding: a row that is still
    /// installing has not added anything you could use yet, so a fast double-tap cannot
    /// advance mid-install.
    private var footer: some View {
        VStack(spacing: 0) {
            Rectangle()
                .fill(PageStyle.rule(theme))
                .frame(height: 0.5)

            Button(action: onContinue) {
                Text("Continue")
                    .font(.system(size: 11.5, weight: .semibold))
                    .foregroundStyle(
                        model.anythingAdded ? PageStyle.onInk(theme) : PageStyle.muted(theme)
                    )
                    .frame(maxWidth: .infinity)
                    .frame(height: 34)
                    .background {
                        // Waiting is an outline, ready is the plate. Dimming the ink fill and the
                        // label together put grey type on a grey plate, which is not a disabled
                        // button, it is an unreadable one: the fill is what the button earns.
                        if model.anythingAdded {
                            plate.fill(PageStyle.ink(theme))
                        } else {
                            plate
                                .fill(PageStyle.fill(theme))
                                .overlay(plate.strokeBorder(PageStyle.rule(theme), lineWidth: 0.5))
                        }
                    }
            }
            .buttonStyle(.plain)
            // `.disabled` dims a button on its own, which stacks a second dimming on top of the
            // one above and greys the label past reading. The dimming is ours; only the press
            // is withheld.
            .allowsHitTesting(model.anythingAdded)
            .padding(.top, 10)
            .padding(.bottom, 2)
        }
        .padding(.top, 4)
    }

    /// The rounded plate both states of Continue are drawn on, so the button keeps one shape
    /// and simply changes what it is made of.
    private var plate: RoundedRectangle {
        RoundedRectangle(cornerRadius: 8, style: .continuous)
    }
}

// MARK: - One row of the catalogue

/// A row says its name and its billing; its action slot says how it is authorised. The two are
/// different facts, so a subscription that needs a key never reads like one that signs in.
private struct ProviderListRow: View {
    @Environment(\.passyTheme) private var theme
    @Bindable var model: OnboardingModel
    var row: ProviderRow
    var last: Bool
    var hovered: Bool
    var api: PassyClient?
    var onConnected: () async -> Void

    @State private var pointerInside = false
    /// What the gateway said when the write failed, in its own words: "no claude-code login on
    /// this machine" is an instruction, and a generic "could not connect" is not.
    @State private var error: String?
    @State private var busy = false

    private var stage: OnboardingModel.Stage? { model.stage(row) }
    /// Whether the row's controls are inert. Only while it is resolving: a row that has been
    /// added stays pressable, because a second account of the same subscription is added the
    /// same way the first was.
    private var locked: Bool { stage == .installing }
    private var formOpen: Bool { model.editing == row.key }
    private var hovering: Bool { pointerInside || hovered }

    var body: some View {
        VStack(spacing: 0) {
            // One button per row, and it is the whole row: pressing "Login" and pressing the
            // row are the same gesture, because they are the same control. The slot is a
            // label, not a second button inside the first: a button nested in a button is
            // the one shape SwiftUI answers with silence.
            Button { model.open(row) } label: { rowContent }
                .buttonStyle(.plain)
                .animation(.easeOut(duration: 0.14), value: formOpen)

            if formOpen {
                if row.auth == .login {
                    signInPanel
                } else {
                    keyForm
                }
            }

            if !last {
                Rectangle()
                    .fill(PageStyle.rule(theme))
                    .frame(height: 0.5)
            }
        }
        .padding(.horizontal, 12)
    }

    /// The row's one line: mark, name, billing, and the action slot.
    private var rowContent: some View {
                HStack(spacing: 12) {
                    VStack(alignment: .leading, spacing: 4) {
                        HStack(spacing: 6) {
                            ConnectionsMark(kind: .brand(row.custom ? "custom" : row.key), size: PageRowMetrics.mark)
                            Text(model.rowName(row))
                                .font(.system(size: PageRowMetrics.name))
                                .foregroundStyle(PageStyle.ink(theme))
                                .lineLimit(1)
                                .truncationMode(.tail)
                        }
                        Text(subtitle)
                            .font(.system(size: 10))
                            // Green when a sign-in has already been found on this machine: the
                            // same news the Connections page reports, in the same colour.
                            .foregroundStyle(
                                model.added(row).isEmpty == false || model.signIn(row) != nil
                                    ? PageStyle.green(theme)
                                    : PageStyle.muted(theme)
                            )
                            .lineLimit(1)
                            .truncationMode(.tail)
                    }

                    Spacer(minLength: 0)

                    // The slot is the button's own box, so its contents are centred in it:
                    // a ring pushed to the trailing edge sat under the button's right corner,
                    // reading as a control that had escaped the column of buttons above it.
                    action
                        .frame(width: 64, height: 24, alignment: .center)
                }
                .padding(.horizontal, 14)
                .padding(.vertical, 12)
                .background {
                    // The hover bleed: 8pt past the gutter on both sides, so the highlight is
                    // wide enough to reach the panel edge the way the rows do everywhere else.
                    RoundedRectangle(cornerRadius: 8, style: .continuous)
                        .fill(hovering && !locked ? PageStyle.fill(theme) : Color.clear)
                }
                .contentShape(Rectangle())
                // Not `.disabled`: that dims the whole row, and a row that has already been
                // added keeps its full ink — the check says it is done, the grey did not.
                .allowsHitTesting(!locked)
    }

    /// Two facts in one line: what it is billed as, and how many logins this machine already
    /// holds for it. The address is not printed here — the row opens onto a panel that names
    /// the account — because a list of six addresses is a list you stop reading.
    private var subtitle: String {
        // One line, one vocabulary, shared with the Connections page: "1 active" is a
        // connection the gateway holds, "1 found" is a login on this Mac nobody has connected.
        // This row used to say "1 found" for both, so a row that was already added still
        // advertised a sign-in, and a row whose plan was in use counted as nothing.
        model.stateLabel(row)
    }

    // MARK: The action slot

    @ViewBuilder
    private var action: some View {
        switch stage {
        case .installing:
            FlowSpinner(size: 15)
        case .done:
            // The filled circle every added row wears, and the only thing this slot shows
            // once there is nothing left to do to the row.
            ZStack {
                Circle()
                    .fill(PageStyle.ink(theme))
                PageGlyph(symbol: "checkmark", size: 9, weight: .bold)
                    .foregroundStyle(PageStyle.onInk(theme))
            }
            .frame(width: 19, height: 19)
            .transition(.scale(scale: 0.6).combined(with: .opacity))
        case nil:
            if row.installable {
                // The row's promise, drawn where the finger lands. The row itself is the
                // button: it says `Connect` when this Mac already has the login and `Login`
                // when it does not.
                Text(model.signIn(row) != nil ? "Connect" : "Login")
                    .font(.system(size: 10.5, weight: .semibold))
                    .foregroundStyle(PageStyle.onInk(theme))
                    .frame(maxWidth: .infinity)
                    .frame(height: 24)
                    .background(
                        PageStyle.ink(theme),
                        in: RoundedRectangle(cornerRadius: 6, style: .continuous)
                    )
            } else {
                // Everything else is authorised with a key you paste, so the slot is a ring:
                // a tap opens the fields, it does not add anything.
                ZStack {
                    Circle()
                        .strokeBorder(
                            formOpen ? PageStyle.ink(theme) : PageStyle.rule(theme),
                            lineWidth: 1.5
                        )
                    if formOpen {
                        Circle()
                            .fill(PageStyle.ink(theme))
                            .frame(width: 7, height: 7)
                    }
                }
                .frame(width: 17, height: 17)
            }
        }
    }

    // MARK: A sign-in's panel

    /// One button, because a login has nothing to fill in: the credential is the browser's,
    /// and the account is whatever it already signed in as.
    private var signInPanel: some View {
        VStack(alignment: .leading, spacing: 8) {
            // Neither branch names the host: the row above already names the provider, and
            // what the sentence owes you is the reassurance — plus, when a login already
            // exists on this machine, which one, the only fact a tap cannot tell you.
            // While a sign-in is in flight the gateway is waiting on a browser tab it opened
            // for up to six minutes. A spinner in a slot is not enough to say that: this is the
            // one thing the person has to do, and it happens in another window.
            if busy, row.auth == .login {
                Text("Finish signing in in the browser tab that opened. This waits six minutes.")
            } else if let signIn = model.signIn(row) {
                Text("Already signed in on this Mac as ")
                    + Text(signIn.account).fontWeight(.medium).foregroundColor(PageStyle.ink(theme))
                    + Text(", found in ")
                    + Text(signIn.from).foregroundColor(PageStyle.ink(theme).opacity(0.8))
                    + Text(". Passy never sees your password.")
            } else {
                Text("Passy never sees your password.")
            }

            if let error {
                Text(error)
                    .font(.system(size: 10.5))
                    .foregroundStyle(PageStyle.danger)
                    .fixedSize(horizontal: false, vertical: true)
            }

            HStack(spacing: 6) {
                Spacer(minLength: 0)

                Button("Not now") { model.close() }
                    .buttonStyle(.plain)
                    .font(.system(size: 11))
                    .foregroundStyle(PageStyle.muted(theme))
                    .padding(.horizontal, 8)
                    .frame(height: 26)
                    .background(PageStyle.fill(theme), in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                    .opacity(0.9)

                Button { Task { await connect() } } label: {
                    HStack(spacing: 5) {
                        if busy {
                            FlowSpinner(size: 11)
                        } else {
                            ConnectionsMark(kind: .brand(row.key), size: 12)
                        }
                                Text(model.signIn(row) != nil ? "Connect" : "Sign in")
                            .font(.system(size: 11, weight: .medium))
                    }
                    .foregroundStyle(PageStyle.ink(theme))
                    .padding(.horizontal, 10)
                    .frame(height: 26)
                    .background(PageStyle.fill(theme), in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                }
                .buttonStyle(.plain)
                .allowsHitTesting(!busy)
            }
        }
        .font(.system(size: 11))
        .foregroundStyle(PageStyle.ink(theme).opacity(0.7))
        .lineSpacing(4)
        .padding(.horizontal, 2)
        .padding(.top, 2)
        .padding(.bottom, 12)
    }

    // MARK: The write

    /// One press, one connection. The write itself lives on the model, so a capture can run
    /// it without a pointer and the flow has one copy of it.
    private func connect() async {
        guard !busy else { return }
        error = nil
        busy = true
        defer { busy = false }
        if let failure = await model.connect(row, api: api) {
            error = failure
            return
        }
        await onConnected()
    }

    // MARK: A key's form

    /// Three things no list can infer: a name to recognise it by, a URL to reach it at, and
    /// the token that proves the request is yours. The panel is only ever a key or an
    /// endpoint, so a sign-in never reaches it.
    private var keyForm: some View {
        VStack(alignment: .leading, spacing: 6) {
            OnboardingField(
                label: row.custom ? "Name" : "Key name",
                text: $model.draftName,
                placeholder: "Work"
            )

            if row.custom {
                OnboardingField(
                    label: "Base URL",
                    text: $model.draftUrl,
                    placeholder: "https://domain.com/v1"
                )

                VStack(alignment: .leading, spacing: 4) {
                    Text("Type")
                        .font(.system(size: 10))
                        .foregroundStyle(PageStyle.muted(theme))

                    BillingKindChips(kind: $model.draftKind)
                }
            }

            VStack(alignment: .leading, spacing: 3) {
                OnboardingField(
                    label: "API KEY",
                    text: $model.draftKey,
                    placeholder: "Paste your key",
                    secure: true
                )
                Text("Stored locally and used by your agents instead of a login.")
                    .font(.system(size: 10))
                    .foregroundStyle(PageStyle.muted(theme))
            }

            if let error {
                Text(error)
                    .font(.system(size: 10.5))
                    .foregroundStyle(PageStyle.danger)
                    .fixedSize(horizontal: false, vertical: true)
            }

            HStack(spacing: 6) {
                Button { Task { await connect() } } label: {
                    Text(busy ? "Adding" : "Add provider")
                        .font(.system(size: 10.5, weight: .semibold))
                        .foregroundStyle(
                            model.canCommit(row) ? PageStyle.onInk(theme) : PageStyle.muted(theme)
                        )
                        .frame(maxWidth: .infinity)
                        .frame(height: 28)
                        // Same two states as Continue, and the same reason: an outline reads as
                        // waiting, a plate as ready, and dimming both ends put grey on grey. An
                        // outline also keeps it from looking like the Cancel beside it.
                        .background {
                            let shape = RoundedRectangle(cornerRadius: 7, style: .continuous)
                            if model.canCommit(row) {
                                shape.fill(PageStyle.ink(theme))
                            } else {
                                shape.strokeBorder(PageStyle.rule(theme), lineWidth: 0.5)
                            }
                        }
                }
                .buttonStyle(.plain)
                .allowsHitTesting(model.canCommit(row) && !busy)

                Button("Cancel") { model.close() }
                    .buttonStyle(.plain)
                    .font(.system(size: 10.5))
                    .foregroundStyle(PageStyle.muted(theme))
                    .padding(.horizontal, 10)
                    .frame(height: 28)
                    .background(PageStyle.fill(theme), in: RoundedRectangle(cornerRadius: 7, style: .continuous))
            }
            .padding(.top, 2)
        }
        .padding(.horizontal, 2)
        .padding(.bottom, 12)
    }
}

// MARK: - Create your Card

/// Page two: the key those providers are for.
///
/// The providers are on this page, not on a settings screen somewhere, because a key without
/// providers routes nowhere and the moment you create one is the moment you know which
/// accounts you want it pointed at. Every connected provider starts **on**: a key that reaches
/// nothing is a dud.
struct CreateCardScreen: View {
    @Environment(\.passyTheme) private var theme
    @Bindable var model: OnboardingModel
    var onCreate: () -> Void
    /// The way back to page one, offered only when there is nothing to switch on.
    var onAddProvider: () -> Void
    /// Whether the card is being written to the gateway, which is the one slow step here.
    var creating: Bool = false

    var body: some View {
        VStack(spacing: 0) {
            Text("Create your Card")
                .font(.system(size: 24))
                .foregroundStyle(PageStyle.ink(theme))
                .frame(maxWidth: .infinity)

            Text("Cards are virtual keys which combine multiple providers.")
                .font(.system(size: 11.5))
                .foregroundStyle(PageStyle.muted(theme))
                .frame(maxWidth: .infinity)
                .padding(.top, 10)

            VStack(alignment: .leading, spacing: 5) {
                Text("Card name")
                    .font(.system(size: 10))
                    .foregroundStyle(PageStyle.muted(theme))
                OnboardingFieldBox(text: $model.cardName, placeholder: "Default")
            }
            .padding(.top, 16)

            Text("Providers")
                .font(.system(size: 10, weight: .medium))
                .tracking(0.4)
                .foregroundStyle(PageStyle.muted(theme))
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.top, 16)

            ScrollView(.vertical) {
                LazyVStack(spacing: 0) {
                    ForEach(Array(model.connections.enumerated()), id: \.element.id) { index, connection in
                        ConnectionRow(
                            model: model,
                            connection: connection,
                            first: index == 0,
                            last: index == model.connections.count - 1
                        )
                    }
                }
                // The label already sits 16 above the list, and the row carries its own air.
                // A third and fourth inset here read as a gap with nothing in it.
                .padding(.bottom, 6)
            }
            .scrollIndicators(.never)

            if model.connections.isEmpty {
                VStack(spacing: 8) {
                    Text("Connect a provider first.")
                        .font(.system(size: 11))
                        .foregroundStyle(PageStyle.muted(theme))
                    // The prototype's empty state is a dead end: it says there is nothing to
                    // pick and offers no way back to the list that would fix it.
                    Button("Add a provider") { onAddProvider() }
                        .buttonStyle(.plain)
                        .font(.system(size: 11, weight: .medium))
                        .foregroundStyle(PageStyle.ink(theme))
                }
                .frame(maxWidth: .infinity)
                .padding(.vertical, 24)
            }

            footer
        }
        .padding(.horizontal, 20)
        // Arriving on this page accepts everything connected, so "Create card" is live without
        // six switches being flipped first; turning one off still works and sticks.
        .onAppear { model.pickAll() }
    }

    private var footer: some View {
        VStack(spacing: 0) {
            Rectangle()
                .fill(PageStyle.rule(theme))
                .frame(height: 0.5)

            Button(action: onCreate) {
                Group {
                    if creating {
                        FlowSpinner(size: 14)
                            .foregroundStyle(PageStyle.onInk(theme))
                    } else {
                        Text("Create card")
                            .font(.system(size: 11.5, weight: .semibold))
                    }
                }
                .foregroundStyle(PageStyle.onInk(theme))
                .frame(maxWidth: .infinity)
                .frame(height: 34)
                // Waiting is an outline, ready is the plate: the same two states Continue has,
                // for the same reason — dimming both put grey type on a grey plate.
                .background {
                    let shape = RoundedRectangle(cornerRadius: 8, style: .continuous)
                    if model.canCreate {
                        shape.fill(PageStyle.ink(theme))
                    } else {
                        shape.strokeBorder(PageStyle.rule(theme), lineWidth: 0.5)
                    }
                }
            }
            .buttonStyle(.plain)
            .allowsHitTesting(model.canCreate && !creating)
            .padding(.top, 12)
            .padding(.bottom, 2)
        }
        .padding(.top, 4)
    }
}

/// One account on the card: mark, name, the line that says which account it is, and the switch.
private struct ConnectionRow: View {
    @Environment(\.passyTheme) private var theme
    @Bindable var model: OnboardingModel
    var connection: Connection
    /// The first row sits closer to its heading than the rows below it do to each other:
    /// the heading is the list's label, not a row of its own.
    var first: Bool = false
    var last: Bool

    private var on: Bool { model.picked.contains(connection.key) }

    var body: some View {
        VStack(spacing: 0) {
            HStack(alignment: .top, spacing: 12) {
                VStack(alignment: .leading, spacing: 2) {
                    HStack(spacing: 6) {
                        // The same recipe as every other row in the app, page one included: an
                        // account row and a catalogue row are told apart by what hangs under
                        // the name, not by how big the mark is.
                        ConnectionsMark(kind: .brand(connection.brand), size: PageRowMetrics.mark)
                        Text(connection.name)
                            .font(.system(size: PageRowMetrics.name))
                            .foregroundStyle(PageStyle.ink(theme))
                            .lineLimit(1)
                            .truncationMode(.tail)
                    }
                    Text(OnboardingModel.line(for: connection))
                        .font(.system(size: 10))
                        .foregroundStyle(PageStyle.muted(theme))
                        .lineLimit(1)
                        .truncationMode(.tail)
                }

                Spacer(minLength: 0)

                PageSwitch(on: on) { model.toggle(connection, on: $0) }
                    .help("Accept \(connection.name) on this card")
                    .padding(.top, 1)
            }
            .padding(.horizontal, 6)
            .padding(.top, first ? 6 : 10)
            .padding(.bottom, 10)

            if !last {
                Rectangle()
                    .fill(PageStyle.rule(theme))
                    .frame(height: 0.5)
            }
        }
    }
}

// MARK: - The flow's own parts

/// The way out of a flow. The tab strip is gone while a flow runs, and the tabs were the only
/// exit from one, so this takes their place in the corner the strip's right edge used to hold.
// MARK: - Send your first request

/// Page three: the card exists, and this is what to do with it.
///
/// The two things a person copies once and keeps, the card's key and the gateway's address,
/// belong on the page that hands over the card rather than in Settings, where you would go
/// looking for them in the middle of a setup you have not finished. Both are drawn the way the
/// pages they belong to draw them: the card as Cards draws it, with the key masked, and the
/// address as Settings draws it, in one line with its copy button.
struct FirstRequestScreen: View {
    @Environment(\.passyTheme) private var theme
    var card: CardRecord
    /// The port the gateway bound, printed the same way Settings prints it.
    var port: String
    /// A model the new card can actually reach, so the pasted request answers first time.
    /// With no catalogue to name one from it says `your-model` rather than a guess.
    var model: String = "your-model"
    /// The connections the card was made from, so its marks are the providers it holds
    /// instead of a reference set that named a card this install never created.
    var choices: [ProviderChoice] = []
    var onDone: () -> Void

    /// Whether the endpoint's copy answered with a tick last.
    @State private var copied = false

    var body: some View {
        VStack(spacing: 0) {
            // The flow's heading, in the flow's own type: the other two pages introduce
            // themselves, and this one used to open on a label — the last step of a flow
            // reading as a settings section.
            Text("Send your first request")
                .font(.system(size: 24))
                .foregroundStyle(PageStyle.ink(theme))
                .frame(maxWidth: .infinity)
                .padding(.horizontal, 10)

            Text("Your card is ready. Point an agent at this address with its key.")
                .font(.system(size: 11.5))
                .foregroundStyle(PageStyle.muted(theme))
                .multilineTextAlignment(.center)
                .frame(maxWidth: .infinity)
                .padding(.top, 10)
                .padding(.horizontal, 10)

            VStack(spacing: 0) {
                // The address first, the card second: the URL is the thing you paste into
                // an agent before there is anything to paste it with, and it was below the
                // card you have to open to reach it.
                PageSection(
                    label: "Endpoint",
                    sentence: "Point your agents at this base URL and they route through Passy Mi."
                ) {
                    EndpointRow(
                        value: port,
                        copied: copied,
                        onCopy: copyEndpoint
                    )
                }
                .padding(.top, 18)

                // The card, as the Cards page draws it: same component, same measurements.
                // This page used to restate the key in its own two plates, which put a second
                // drawing of a card on the one page that has a real card to point at.
                CardBlock(card: card, choices: choices, open: false, onSave: { _ in })
                    .padding(.top, 14)
            }

            // The page hands over the address and the card. It used to end with a curl
            // example and a spacer above it, which put a terminal command and a band of empty
            // panel under the two things the page is actually for: the address is the whole
            // interface, and the page is shorter and truer without a third block.
            Spacer(minLength: 0)

            footer
        }
        // 10, the Cards page's own gutter, because this page is showing that page's card:
        // at the flow's 20 the card sat in a narrower column than it does in its own page.
        .padding(.horizontal, 10)
    }

    /// One write, so the two copies on this page cannot disagree about how.
    private func copyToPasteboard(_ string: String) {
        let pasteboard = NSPasteboard.general
        pasteboard.clearContents()
        pasteboard.setString(string, forType: .string)
    }

    private func copyEndpoint() {
        // The same host the row prints, from the same place the rest of the app asks for it:
        // a copy button that hands over a different host than the one on screen is two
        // answers to one question.
        copyToPasteboard("http://\(GatewayController.host):\(port)/v1")
        copied = true
        Task {
            try? await Task.sleep(nanoseconds: 1_400_000_000)
            if copied { copied = false }
        }
    }

    private var footer: some View {
        VStack(spacing: 0) {
            Rectangle()
                .fill(PageStyle.rule(theme))
                .frame(height: 0.5)

            Button(action: onDone) {
                Text("Done")
                    .font(.system(size: 11.5, weight: .semibold))
                    .foregroundStyle(PageStyle.onInk(theme))
                    .frame(maxWidth: .infinity)
                    .frame(height: 34)
                    .background(
                        PageStyle.ink(theme),
                        in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                    )
            }
            .buttonStyle(.plain)
            .padding(.top, 12)
            .padding(.bottom, 2)
        }
        .padding(.top, 8)
    }
}

/// The appearance switch, as a bare glyph in the flow's top-left corner.
///
/// A page keeps it in the foot, but a flow has neither header nor foot: the corners are all
/// that is left, and the close control already holds one of them. No plate, even on hover —
/// a filled tile 16pt from the window's corner reads as a window control, and this one
/// belongs to the panel.
struct FlowThemeButton: View {
    @Environment(\.passyTheme) private var theme
    var action: () -> Void

    @State private var hovering = false

    var body: some View {
        Button(action: action) {
            PageGlyph(symbol: glyph, size: 13, weight: .medium)
                .foregroundStyle(PageStyle.ink(theme).opacity(hovering ? 0.9 : 0.55))
                .frame(width: 26, height: 26)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        // The icon shows the mode you are in; the help names where the press goes.
        .help("Switch to \(theme.next.label.lowercased()) appearance")
        .accessibilityLabel("Appearance")
    }

    /// One glyph per appearance, the pair the foot switch uses.
    private var glyph: String {
        switch theme {
        case .dark: "moon"
        case .glass: "drop"
        case .light: "sun.max"
        }
    }
}

struct FlowCloseButton: View {
    @Environment(\.passyTheme) private var theme
    var action: () -> Void

    @State private var hovering = false

    var body: some View {
        Button(action: action) {
            PageGlyph(symbol: "xmark", size: 12, weight: .medium)
                .foregroundStyle(PageStyle.ink(theme).opacity(hovering ? 0.9 : 0.55))
                .frame(width: 26, height: 26)
                .background(
                    hovering ? PageStyle.fill(theme) : Color.clear,
                    in: RoundedRectangle(cornerRadius: 7, style: .continuous)
                )
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .help("Close")
        .accessibilityLabel("Close")
    }
}

/// A labelled field, the treatment both pages use so they match each other.
struct OnboardingField: View {
    @Environment(\.passyTheme) private var theme
    var label: String
    @Binding var text: String
    var placeholder: String
    var secure = false

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(label)
                .font(.system(size: 10))
                .foregroundStyle(PageStyle.muted(theme))
            OnboardingFieldBox(text: $text, placeholder: placeholder, secure: secure)
        }
    }
}

/// The box itself: 11.5pt in a 7pt well, filled and ringed, with the rails appearing only
/// while it has the keyboard.
struct OnboardingFieldBox: View {
    @Environment(\.passyTheme) private var theme
    @Binding var text: String
    var placeholder: String
    var secure = false

    @FocusState private var focused: Bool

    var body: some View {
        Group {
            if secure {
                SecureField("", text: $text, prompt: prompt)
            } else {
                TextField("", text: $text, prompt: prompt)
            }
        }
        .textFieldStyle(.plain)
        .font(.system(size: 11.5))
        .foregroundStyle(PageStyle.ink(theme))
        .focused($focused)
        .padding(.horizontal, 8)
        .padding(.vertical, 6)
        .background(PageStyle.fill(theme), in: RoundedRectangle(cornerRadius: 7, style: .continuous))
        .overlay {
            RoundedRectangle(cornerRadius: 7, style: .continuous)
                .strokeBorder(
                    PageStyle.ink(theme).opacity(focused ? 0.28 : 0.06),
                    lineWidth: 0.5
                )
        }
        .onTapGesture { focused = true }
    }

    private var prompt: Text {
        Text(placeholder).foregroundStyle(PageStyle.ink(theme).opacity(0.38))
    }
}

/// A custom endpoint's billing: two segments in one well, so the pair reads as one choice.
struct BillingKindChips: View {
    @Environment(\.passyTheme) private var theme
    @Binding var kind: BillingKind

    private let options: [BillingKind] = [.subscription, .usage]

    var body: some View {
        HStack(spacing: 1) {
            ForEach(options, id: \.self) { option in
                let on = kind == option
                Button { kind = option } label: {
                    Text(option.label)
                        .font(.system(size: 10.5, weight: on ? .semibold : .regular))
                        .foregroundStyle(on ? PageStyle.onInk(theme) : PageStyle.muted(theme))
                        .frame(maxWidth: .infinity)
                        .frame(height: 22)
                        .background(
                            on ? PageStyle.ink(theme) : Color.clear,
                            in: RoundedRectangle(cornerRadius: 5, style: .continuous)
                        )
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
            }
        }
        .padding(3)
        .background(PageStyle.fill(theme), in: RoundedRectangle(cornerRadius: 7, style: .continuous))
        .overlay {
            RoundedRectangle(cornerRadius: 7, style: .continuous)
                .strokeBorder(PageStyle.rule(theme), lineWidth: 0.5)
        }
    }
}

/// Work in progress: three quarters of a circle, turning.
///
/// A gap in the ring is what reads as motion — a full circle looks still however fast it
/// spins. The eased quarter turns are the refresh control's, so the panel has one idea of what
/// work looks like wherever it happens.
struct FlowSpinner: View {
    @Environment(\.passyTheme) private var theme
    var size: CGFloat

    @State private var turn = 0.0
    private let secondsPerTurn: Double = 0.9

    var body: some View {
        Circle()
            .trim(from: 0, to: 0.75)
            .stroke(
                PageStyle.ink(theme).opacity(0.55),
                style: StrokeStyle(lineWidth: 1.6, lineCap: .round)
            )
            .frame(width: size, height: size)
            .rotationEffect(.degrees(turn * 360))
            .task {
                while !Task.isCancelled {
                    withAnimation(.easeInOut(duration: secondsPerTurn)) { turn += 1 }
                    try? await Task.sleep(for: .milliseconds(Int(secondsPerTurn * 1000)))
                }
            }
    }
}
