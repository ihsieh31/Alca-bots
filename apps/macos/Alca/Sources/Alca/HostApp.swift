import AppKit
import SwiftUI
import WebKit
import HostPolicy

@main
@MainActor
struct HostApp: App {
    private let policy: HostPolicy? = {
        guard let pin = Bundle.main.url(forResource: "TrustedOrigin", withExtension: "txt"),
              let value = try? String(contentsOf: pin, encoding: .utf8) else { return nil }
        return HostPolicy(value)
    }()

    var body: some Scene {
        WindowGroup("Alca") {
            if let policy {
                ClientWindow(policy: policy)
            } else {
                Text("缺少有效的主機來源，請在本機重新建置 Alca。").padding(32)
            }
        }
    }
}

@MainActor
private struct ClientWindow: View {
    let policy: HostPolicy
    @State private var homeRequest = 0
    @State private var failed = false

    var body: some View {
        VStack(spacing: 0) {
            HStack {
                Label(policy.display, systemImage: "network").textSelection(.enabled)
                Spacer()
                if failed { Text("無法載入主機頁面").foregroundStyle(.red) }
                Button("回到首頁") { homeRequest += 1 }
            }.padding(12)
            Divider()
            WebContainer(policy: policy, homeRequest: homeRequest, failed: $failed)
        }
        .frame(minWidth: 660, minHeight: 480)
    }
}

@MainActor
private struct WebContainer: NSViewRepresentable {
    let policy: HostPolicy
    let homeRequest: Int
    @Binding var failed: Bool

    func makeCoordinator() -> Coordinator { Coordinator(policy, failed: $failed) }

    func makeNSView(context: Context) -> WKWebView {
        let config = WKWebViewConfiguration()
        config.websiteDataStore = .nonPersistent()
        config.preferences.javaScriptCanOpenWindowsAutomatically = false
        let view = WKWebView(frame: .zero, configuration: config)
        view.navigationDelegate = context.coordinator
        return view
    }

    func updateNSView(_ view: WKWebView, context: Context) {
        guard context.coordinator.loaded != homeRequest else { return }
        context.coordinator.loaded = homeRequest
        view.load(URLRequest(url: policy.home))
    }

    static func dismantleNSView(_ view: WKWebView, coordinator: Coordinator) {
        view.navigationDelegate = nil
        view.stopLoading()
    }

    @MainActor
    final class Coordinator: NSObject, WKNavigationDelegate {
        let policy: HostPolicy
        let failed: Binding<Bool>
        var loaded: Int?

        init(_ policy: HostPolicy, failed: Binding<Bool>) {
            self.policy = policy
            self.failed = failed
        }

        func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction,
                     decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
            let destination: Destination = action.targetFrame.map { $0.isMainFrame ? .main : .subframe } ?? .newWindow
            let decision = policy.decide(action.request.url, destination: destination,
                                         source: action.sourceFrame.request.url,
                                         sourceIsMain: action.sourceFrame.isMainFrame,
                                         clicked: action.navigationType == .linkActivated,
                                         method: action.request.httpMethod)
            switch decision {
            case .allow:
                decisionHandler(.allow)
            case .block:
                decisionHandler(.cancel)
            case .confirmExternal(let origin):
                decisionHandler(.cancel)
                guard let url = action.request.url, let window = webView.window,
                      window.attachedSheet == nil else { return }
                let alert = NSAlert()
                alert.messageText = "在預設瀏覽器開啟外部連結？"
                alert.informativeText = origin
                alert.addButton(withTitle: "取消")
                alert.addButton(withTitle: "在瀏覽器開啟")
                alert.beginSheetModal(for: window) { answer in
                    if answer == .alertSecondButtonReturn { NSWorkspace.shared.open(url) }
                }
            }
        }

        func webView(_ webView: WKWebView, decidePolicyFor response: WKNavigationResponse,
                     decisionHandler: @escaping (WKNavigationResponsePolicy) -> Void) {
            let allowed = response.canShowMIMEType &&
                policy.permitsResponse(response.response.url, mainFrame: response.isForMainFrame)
            decisionHandler(allowed ? .allow : .cancel)
        }

        func webView(_ webView: WKWebView, didReceive challenge: URLAuthenticationChallenge,
                     completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
            let tls = challenge.protectionSpace.authenticationMethod == NSURLAuthenticationMethodServerTrust
            completionHandler(tls ? .performDefaultHandling : .cancelAuthenticationChallenge, nil)
        }

        func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
            failed.wrappedValue = false
        }

        func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!,
                     withError error: Error) { showFailure(error) }

        func webView(_ webView: WKWebView, didFail navigation: WKNavigation!,
                     withError error: Error) { showFailure(error) }

        private func showFailure(_ error: Error) {
            if (error as NSError).code != NSURLErrorCancelled { failed.wrappedValue = true }
        }
    }
}
