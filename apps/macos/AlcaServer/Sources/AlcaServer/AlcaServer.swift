import AppKit
import SwiftUI
import DrillCore

@main
@MainActor
struct AlcaServerApp: App {
    @StateObject private var model = MenuModel()

    var body: some Scene {
        MenuBarExtra("Alca Server", systemImage: "externaldrive.badge.checkmark") {
            DrillMenu(model: model)
        }
        .menuBarExtraStyle(.window)
    }
}

@MainActor
final class MenuModel: ObservableObject {
    @Published private(set) var drill = Drill()
    @Published private(set) var receipt = ""
    @Published private(set) var invalidVolume = false

    func editReceipt(_ value: String) {
        guard !drill.busy else { return }
        receipt = value
        drill.invalidateResult()
    }

    func choose() {
        guard !drill.busy else { return }
        let panel = NSOpenPanel()
        panel.title = "選取本機演練目錄"
        panel.canChooseDirectories = true
        panel.canChooseFiles = false
        panel.allowsMultipleSelection = false
        panel.canCreateDirectories = false
        guard panel.runModal() == .OK, let url = panel.url else { return }
        let values = try? url.resourceValues(forKeys: [.volumeIsLocalKey])
        drill.select(values?.volumeIsLocal == true ? url.resolvingSymlinksInPath() : nil)
        invalidVolume = drill.root == nil
        receipt = ""
    }

    func start(verify: Bool) {
        guard let request = drill.begin(verify: verify ? receipt : nil) else { return }
        Task {
            let result = await Task.detached(priority: .userInitiated) {
                request.runBundled()
            }.value
            drill.finish(result)
            switch result {
            case .created(let ref), .incomplete(let ref): receipt = ref.text
            default: break
            }
        }
    }
}

@MainActor
struct DrillMenu: View {
    @ObservedObject var model: MenuModel

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Label("Alca Server", systemImage: "externaldrive").font(.headline)
            Text("離線備份演練").font(.title2.bold())
            Text("僅限合成資料。保留最近七份，請另存收據。")
                .foregroundStyle(.secondary)
            Divider()
            Button("選取本機目錄…") { model.choose() }
                .disabled(model.drill.busy)
            Text(model.drill.root?.path ?? (model.invalidVolume ? "請選擇本機演練目錄" : "尚未選取目錄"))
                .font(.caption).textSelection(.enabled)
            Button("建立演練備份") { model.start(verify: false) }
                .disabled(model.drill.busy || model.drill.root == nil)
            Divider()
            Text("可信收據").font(.headline)
            TextField("備份 ID 與 SHA256", text: Binding(get: { model.receipt }, set: model.editReceipt), axis: .vertical)
                .font(.system(.caption, design: .monospaced))
                .lineLimit(2...4).textFieldStyle(.roundedBorder)
                .disabled(model.drill.busy)
            Button("以收據驗證") { model.start(verify: true) }
                .disabled(model.drill.busy || model.drill.root == nil || Receipt(model.receipt) == nil)
            status
            Divider()
            Button("結束 Alca Server") { NSApp.terminate(nil) }.disabled(model.drill.busy)
        }
        .padding(18)
        .frame(width: 370)
        .fixedSize(horizontal: false, vertical: true)
    }

    @ViewBuilder private var status: some View {
        switch model.drill.outcome {
        case .ready: EmptyView()
        case .running: ProgressView("處理中…").controlSize(.small)
        case .failed: Text("操作失敗。請檢查管理員權限、演練目錄與收據。").foregroundStyle(.red)
        case .created(let pin): Text("已建立 \(pin.id)。請另存上方收據。")
        case .incomplete(let pin): Text("已發布 \(pin.id)，清理未完成。請另存收據並驗證。").foregroundStyle(.orange)
        case .verified(let pin): Text("已驗證 \(pin.id)").foregroundStyle(.green)
        }
    }
}
