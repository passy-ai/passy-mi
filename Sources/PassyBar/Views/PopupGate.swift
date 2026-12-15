import Foundation

/// One hover card at a time.
///
/// A card hangs over the bar it explains, and the next bar can sit behind it. Without a single
/// owner, that next bar could open its own card while the first was still on screen; the
/// pointer then appeared to pass through a card that was visibly there. The gate does not care
/// which card is open. It only says that a card which has started closing must finish doing so
/// before another can take its place.
///
/// Sources are keyed, not just the card, so two pieces of the same card (an arc and its legend
/// row, for example) never cancel each other during the handoff.
final class PopupGate {
    private(set) var active: String?
    private var open: Set<String> = []
    private var order: [String] = []
    private var pending: String?
    private var activationToken = 0
    /// Called whenever `active` changes, including the delayed handover to the next card.
    var onChange: (() -> Void)?

    /// Requests a card. Repeating an open request is free, and a request for another card is
    /// held only until the active one has gone.
    func request(_ id: String, _ inside: Bool) {
        if inside {
            if open.insert(id).inserted { order.append(id) }
            if active == nil {
                // A new request while nothing is up wins immediately; it is the card the
                // pointer is on, not a stale handover from the exit grace.
                activationToken += 1
                active = id
                pending = nil
                onChange?()
            } else if active != id {
                pending = id
            }
        } else {
            open.remove(id)
            order.removeAll { $0 == id }
            if pending == id { pending = nil }
            guard active == id else { return }
            active = nil
            onChange?()
            scheduleHandover()
        }
    }

    /// Drops every request, for an action that changes the page under the pointer.
    func dismiss() {
        open.removeAll()
        order.removeAll()
        pending = nil
        activationToken += 1
        guard active != nil else { return }
        active = nil
        onChange?()
    }

    /// A tiny pause after a card disappears, so a request already on its way from the next
    /// target lands before an older, still-inside request is promoted.
    private func scheduleHandover() {
        activationToken += 1
        let token = activationToken
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.03) { [weak self] in
            guard let self, self.activationToken == token, self.active == nil else { return }
            let next = self.pending.flatMap { self.open.contains($0) ? $0 : nil }
                ?? self.order.last(where: { self.open.contains($0) })
            self.pending = nil
            guard let next else { return }
            self.active = next
            self.onChange?()
        }
    }
}
