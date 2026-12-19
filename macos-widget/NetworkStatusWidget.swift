import SwiftUI
import WidgetKit

struct StatusEntry: TimelineEntry {
    let date: Date
    let snapshot: Snapshot
    var stale = false

    static let example = Self(
        date: .now,
        snapshot: Snapshot(
            sampledAt: .now, router: .online, latency: 0.48, core: true, monitor: .healthy,
            google: "香港 01", youtube: "日本 02",
            activity: Activity(
                connections: 1482, errors: 16, sources: 4, pending: 3,
                direct: 1256, hongKong: 140, japan: 86, other: 0,
                lastError: .init(class: "连接超时", route: "DIRECT", time: .now.addingTimeInterval(-240)),
                correction: .init(mode: "observe", paused: false, active: 2, attention: 1, probes: 8)
            )
        )
    )
}

struct StatusProvider: TimelineProvider {
    func placeholder(in context: Context) -> StatusEntry { .example }

    func getSnapshot(in context: Context, completion: @escaping (StatusEntry) -> Void) {
        Task {
            let entry = await loadEntry()
            completion(context.isPreview && entry.snapshot.sampledAt == nil ? .example : entry)
        }
    }

    func getTimeline(in context: Context, completion: @escaping (Timeline<StatusEntry>) -> Void) {
        Task {
            let entry = await loadEntry()
            let refresh = entry.date.addingTimeInterval(WidgetSettings.refreshAfter)
            let expires = entry.date.addingTimeInterval(WidgetSettings.staleAfter)
            let stale = StatusEntry(date: expires, snapshot: entry.snapshot, stale: true)
            let entries = entry.snapshot.sampledAt == nil ? [entry] : [entry, stale]
            completion(Timeline(entries: entries, policy: .after(refresh)))
        }
    }

    private func loadEntry() async -> StatusEntry {
        let snapshot = await SnapshotLink.request()
        return StatusEntry(date: .now, snapshot: snapshot ?? .unavailable)
    }
}

@main
struct NetworkStatusWidget: Widget {
    var body: some WidgetConfiguration {
        StaticConfiguration(kind: WidgetSettings.kind, provider: StatusProvider()) { entry in
            RouterWidgetContent(entry: entry)
                .containerBackground(for: .widget) {
                    Color(nsColor: .windowBackgroundColor)
                }
                .widgetURL(SnapshotLink.pageURL)
        }
        .configurationDisplayName("路由器状态")
        .description("查看网关与路由器节点、24 小时分流统计、异常和持续纠偏状态。")
        .supportedFamilies([.systemMedium, .systemLarge])
    }
}

private struct RouterWidgetContent: View {
    @Environment(\.widgetFamily) private var family
    let entry: StatusEntry

    var body: some View {
        if family == .systemLarge {
            RouterDashboard(snapshot: entry.snapshot, stale: entry.stale)
        } else {
            StatusCard(snapshot: entry.snapshot, stale: entry.stale)
        }
    }
}
