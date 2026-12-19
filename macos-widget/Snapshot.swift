import Foundation

struct Snapshot: Codable, Sendable {
    enum Router: String, Codable {
        case online, noReply, unavailable
    }

    enum Monitor: String, Codable {
        case healthy, degraded, unavailable
    }

    let sampledAt: Date?
    let router: Router
    let latency: Double?
    let core: Bool
    let monitor: Monitor
    let google: String?
    let youtube: String?
    var activity: Activity? = nil

    static let unavailable = Self(
        sampledAt: nil, router: .unavailable, latency: nil, core: false,
        monitor: .unavailable, google: nil, youtube: nil
    )
}

struct Activity: Codable, Sendable {
    struct RecentError: Codable, Sendable {
        let `class`: String
        let route: String
        let time: Date
    }

    struct Correction: Codable, Sendable {
        let mode: String
        let paused: Bool
        let active: Int
        let attention: Int
        let probes: Int
    }

    let connections: Int
    let errors: Int
    let sources: Int
    let pending: Int
    let direct: Int
    let hongKong: Int
    let japan: Int
    let other: Int
    let lastError: RecentError?
    let correction: Correction
}

enum WidgetSettings {
    static let kind = "RouteMonitorRouterStatus"
    static let refreshAfter: TimeInterval = 10 * 60
    static let staleAfter: TimeInterval = 45 * 60
}
