import SwiftUI

struct StatusCard: View {
    var snapshot: Snapshot
    var stale: Bool = false

    private var routerLabel: String {
        if stale { return "待读取" }
        switch snapshot.router {
        case .online: return "在线"
        case .noReply: return "无响应"
        case .unavailable: return "未确认"
        }
    }

    private var statusColor: Color {
        if stale { return .secondary }
        switch snapshot.router {
        case .online: return Color(nsColor: .systemGreen)
        case .noReply: return Color(nsColor: .systemOrange)
        case .unavailable: return .secondary
        }
    }

    private var monitorLabel: String {
        if stale { return "数据待更新" }
        switch snapshot.monitor {
        case .healthy: return snapshot.core ? "Mihomo 正常 · 采集正常" : "Mihomo 接口异常 · 采集正常"
        case .degraded: return snapshot.core ? "Mihomo 正常 · 采集异常" : "Mihomo 接口异常 · 采集异常"
        case .unavailable: return "Route Monitor 未连接"
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 6) {
                Image(systemName: "network")
                    .font(.system(size: 13, weight: .medium))
                    .foregroundStyle(.secondary)
                    .accessibilityHidden(true)
                Text("路由器状态")
                    .font(.system(size: 14, weight: .semibold))
                Spacer(minLength: 8)
                if let sampledAt = snapshot.sampledAt, !stale {
                    Text(sampledAt, style: .time)
                        .font(.system(size: 10, weight: .medium, design: .monospaced))
                        .foregroundStyle(.secondary)
                        .accessibilityLabel(Text("采样于 \(sampledAt.formatted(date: .omitted, time: .shortened))"))
                }
            }

            HStack(spacing: 6) {
                Circle()
                    .fill(statusColor)
                    .frame(width: 6, height: 6)
                    .accessibilityHidden(true)
                Text("路由器\(routerLabel)")
                    .font(.system(size: 12, weight: .semibold))
                Spacer(minLength: 8)
                if let latency = snapshot.latency, !stale {
                    Text(latency, format: .number.precision(.fractionLength(1...2)))
                        .font(.system(size: 18, weight: .semibold, design: .rounded))
                        .monospacedDigit()
                        .accessibilityLabel(Text("网关延迟 \(latency, specifier: "%.2f") 毫秒"))
                    Text("ms")
                        .font(.system(size: 10, weight: .medium))
                        .foregroundStyle(.secondary)
                        .accessibilityHidden(true)
                } else {
                    Text("延迟未知")
                        .font(.system(size: 10))
                        .foregroundStyle(.secondary)
                }
            }
            .frame(minHeight: 22)
            .padding(.top, 6)

            Divider().padding(.vertical, 5)

            route("Google", snapshot.google)
            route("YouTube", snapshot.youtube)
                .padding(.top, 3)

            Spacer(minLength: 4)
            Text(monitorLabel)
                .font(.system(size: 10))
                .foregroundStyle(.secondary)
                .lineLimit(1)
        }
    }

    private func route(_ label: String, _ node: String?) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 10) {
            Text(label)
                .font(.system(size: 11, weight: .medium))
                .foregroundStyle(.secondary)
                .frame(width: 59, alignment: .leading)
            Text(stale ? "待更新" : node ?? "未知")
                .font(.system(size: 11, weight: .semibold))
                .lineLimit(1)
                .truncationMode(.middle)
            Spacer(minLength: 0)
        }
        .accessibilityElement(children: .combine)
    }
}
