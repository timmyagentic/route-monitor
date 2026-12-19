import SwiftUI

struct RouterDashboard: View {
    let snapshot: Snapshot
    var stale = false

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            header
            Divider()
            if let activity = snapshot.activity {
                activitySection(activity)
                if activity.connections > 0 {
                    distribution(activity)
                }
                Divider()
                latestError(activity.lastError)
                correction(activity.correction)
                Divider()
            } else {
                Text(snapshot.sampledAt == nil ? "等待 Route Monitor 数据" : "历史统计暂不可用")
                    .foregroundStyle(.secondary)
                    .font(.system(size: 12))
            }
            HStack(spacing: 14) {
                selector("Google", node: snapshot.google)
                selector("YouTube", node: snapshot.youtube)
            }
            Spacer(minLength: 0)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
    }

    private var header: some View {
        VStack(alignment: .leading, spacing: 7) {
            HStack {
                Label("路由器状态", systemImage: "network")
                    .font(.system(size: 17, weight: .semibold))
                Spacer(minLength: 8)
                if let sampledAt = snapshot.sampledAt {
                    HStack(spacing: 4) {
                        if stale {
                            Text("数据已过期")
                        }
                        Text(sampledAt, style: .time)
                            .monospacedDigit()
                    }
                    .font(.system(size: 10, weight: .medium))
                    .foregroundStyle(.secondary)
                }
            }
            HStack(spacing: 6) {
                Circle()
                    .fill(stale ? Color.secondary : (snapshot.router == .online ? Color.green : Color.orange))
                    .frame(width: 6, height: 6)
                    .accessibilityHidden(true)
                Text(routerLabel)
                    .fontWeight(.semibold)
                if let latency = snapshot.latency, !stale {
                    Text("\(latency, specifier: "%.2f") ms")
                        .monospacedDigit()
                }
                Spacer(minLength: 8)
                Text(healthLabel)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
            .font(.system(size: 11))
        }
    }

    private var routerLabel: String {
        if stale { return "状态待更新" }
        switch snapshot.router {
        case .online: return "网关在线"
        case .noReply: return "网关无响应"
        case .unavailable: return "网关未确认"
        }
    }

    private var healthLabel: String {
        if stale { return "上次采样" }
        if snapshot.monitor == .unavailable { return "Route Monitor 未连接" }
        let core = snapshot.core ? "Mihomo 正常" : "Mihomo 异常"
        let collection = snapshot.monitor == .healthy ? "采集正常" : "采集异常"
        return "\(core) · \(collection)"
    }

    private func activitySection(_ activity: Activity) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text("最近 24 小时")
                .font(.system(size: 11, weight: .semibold))
                .foregroundStyle(.secondary)
            HStack(spacing: 8) {
                metric("连接", value: activity.connections)
                metric("错误", value: activity.errors)
                metric("待查域名", value: activity.pending)
                metric("观测来源", value: activity.sources)
            }
        }
    }

    private func metric(_ label: String, value: Int) -> some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(value, format: .number)
                .font(.system(size: 22, weight: .semibold, design: .rounded))
                .monospacedDigit()
                .minimumScaleFactor(0.7)
                .lineLimit(1)
            Text(label)
                .font(.system(size: 10, weight: .medium))
                .foregroundStyle(.secondary)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .combine)
    }

    private func distribution(_ activity: Activity) -> some View {
        let shares = [
            ExitShare(label: "直连", count: activity.direct, color: .teal),
            ExitShare(label: "香港", count: activity.hongKong, color: .blue),
            ExitShare(label: "日本", count: activity.japan, color: .purple),
            ExitShare(label: "其他", count: activity.other, color: .gray),
        ].filter { $0.count > 0 }
        return VStack(alignment: .leading, spacing: 5) {
            Text("实际出口")
                .font(.system(size: 11, weight: .semibold))
            GeometryReader { geometry in
                HStack(spacing: 0) {
                    ForEach(shares) { share in
                        Rectangle()
                            .fill(share.color)
                            .frame(width: geometry.size.width * Double(share.count) / Double(activity.connections))
                    }
                }
                .clipShape(Capsule())
            }
            .frame(height: 5)
            .accessibilityHidden(true)
            HStack(spacing: 10) {
                ForEach(shares) { share in
                    let ratio = Double(share.count) / Double(activity.connections)
                    Text("\(share.label) \(ratio, format: .percent.precision(.fractionLength(0...1)))")
                        .lineLimit(1)
                        .minimumScaleFactor(0.75)
                        .accessibilityLabel(Text("\(share.label)，\(share.count) 条"))
                }
            }
            .font(.system(size: 10, weight: .medium))
            .foregroundStyle(.secondary)
        }
    }

    private func latestError(_ event: Activity.RecentError?) -> some View {
        HStack(spacing: 8) {
            Text("最近异常")
                .font(.system(size: 11, weight: .semibold))
            Spacer(minLength: 0)
            if let event {
                Text("\(event.class) · \(routeLabel(event.route))")
                    .lineLimit(1)
                Text(event.time, style: .time)
                    .monospacedDigit()
            } else {
                Text("24 小时内未记录")
            }
        }
        .font(.system(size: 11))
        .accessibilityElement(children: .combine)
    }

    private func correction(_ status: Activity.Correction) -> some View {
        let mode = status.mode == "auto" ? "自动" : "观察"
        return HStack(spacing: 7) {
            Text("持续纠偏")
                .font(.system(size: 11, weight: .semibold))
            Spacer(minLength: 0)
            if status.mode == "off" {
                Text("已关闭")
            } else {
                Text(status.paused ? "新增调整已暂停" : mode)
                Text("排队 \(status.active)")
                Text("需处理 \(status.attention)")
                Text("取证 \(status.probes)")
            }
        }
        .font(.system(size: 11))
        .accessibilityElement(children: .combine)
    }

    private func selector(_ name: String, node: String?) -> some View {
        VStack(alignment: .leading, spacing: 3) {
            Text(name)
                .font(.system(size: 10, weight: .medium))
                .foregroundStyle(.secondary)
            Text(stale ? "待更新" : node ?? "未知")
                .font(.system(size: 12, weight: .semibold))
                .lineLimit(1)
                .truncationMode(.middle)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .combine)
    }

    private func routeLabel(_ route: String) -> String {
        switch route {
        case "DIRECT": return "直连"
        case "HK": return "香港"
        case "JP": return "日本"
        default: return "其他"
        }
    }
}

private struct ExitShare: Identifiable {
    let label: String
    let count: Int
    let color: Color
    var id: String { label }
}
