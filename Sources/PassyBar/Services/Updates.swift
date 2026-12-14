import Foundation

/// Where the app points for things that live outside it.
///
/// One place, because these are the two links a person can be sent to from inside the panel
/// (the status item's menu and the Settings page) and they must not drift apart. When the
/// product has a real release feed, this is the only file that changes.
enum AppLinks {
    /// The repository the app is published from: its releases are the update feed, and its
    /// issues are where the Feedback section sends a bug report.
    static let repository = URL(string: "https://github.com/passy-ai/passy-mi")!

    static var releases: URL { repository.appendingPathComponent("releases") }
    static var latestReleaseAPI: URL {
        URL(string: "https://api.github.com/repos/passy-ai/passy-mi/releases/latest")!
    }
    static var issues: URL { repository.appendingPathComponent("issues") }
}

/// "Is there a newer Passy?" asked in one place, so the status item's menu and the Settings
/// page cannot give two different answers.
///
/// The check is deliberately small: a version string from the app bundle, the latest release
/// tag from the feed, and a comparison. It does not download anything and it does not keep a
/// timer, because an app that polls for updates behind your back is a behaviour, not a
/// feature. What it does do is tell the truth when it cannot reach the feed rather than
/// claiming to be up to date.
enum Updates {
    enum Outcome: Equatable {
        /// Ahead of the feed, or level with it. Carries the version it checked.
        case current(String)
        /// A release newer than this build exists.
        case available(version: String, page: URL)
        /// The feed could not be read, so nothing can be claimed either way.
        case unreachable(String)
    }

    /// The running build's marketing version, as the bundle states it.
    static var currentVersion: String {
        Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "0"
    }

    /// Ask the release feed. One request, no cache, no retry: a failed check is reported as
    /// one rather than silently retried until it looks like a hang.
    static func check() async -> Outcome {
        var request = URLRequest(url: AppLinks.latestReleaseAPI)
        request.timeoutInterval = 8
        request.setValue("application/vnd.github+json", forHTTPHeaderField: "Accept")

        do {
            let (data, response) = try await URLSession.shared.data(for: request)
            guard let http = response as? HTTPURLResponse else {
                return .unreachable("The update feed answered with something unexpected.")
            }
            guard http.statusCode == 200 else {
                return .unreachable("The update feed is not published yet (HTTP \(http.statusCode)).")
            }
            guard let release = try? JSONDecoder().decode(Release.self, from: data) else {
                return .unreachable("The update feed could not be read.")
            }
            // A tag is "v1.2.3" on a release and "1.2.3" on the app; one form compares.
            let latest = release.tagName.hasPrefix("v")
                ? String(release.tagName.dropFirst())
                : release.tagName
            guard compare(latest, currentVersion) == .orderedDescending else {
                return .current(currentVersion)
            }
            return .available(
                version: latest,
                page: URL(string: release.htmlURL) ?? AppLinks.releases
            )
        } catch {
            return .unreachable("Could not reach the update feed.")
        }
    }

    private struct Release: Decodable {
        var tagName: String
        var htmlURL: String

        enum CodingKeys: String, CodingKey {
            case tagName = "tag_name"
            case htmlURL = "html_url"
        }
    }

    /// Numeric comparison per dotted component, so 1.10 is newer than 1.9 and a suffix such
    /// as "1.2.0-beta" does not compare by string order.
    static func compare(_ lhs: String, _ rhs: String) -> ComparisonResult {
        let left = lhs.split(separator: ".").map { Int($0.prefix(while: \.isNumber)) ?? 0 }
        let right = rhs.split(separator: ".").map { Int($0.prefix(while: \.isNumber)) ?? 0 }
        for index in 0..<max(left.count, right.count) {
            let a = index < left.count ? left[index] : 0
            let b = index < right.count ? right[index] : 0
            if a != b { return a < b ? .orderedAscending : .orderedDescending }
        }
        return .orderedSame
    }
}
