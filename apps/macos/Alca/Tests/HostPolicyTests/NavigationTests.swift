import Foundation
import XCTest
@testable import HostPolicy

final class NavigationTests: XCTestCase {
    let policy = HostPolicy("https://alca.example.test")!

    func testConfiguration() {
        XCTAssertEqual(HostPolicy("HTTPS://ALCA.EXAMPLE.TEST:443/")?.display, "https://alca.example.test")
        XCTAssertEqual(HostPolicy("https://alca.example.test:8443")?.home.absoluteString,
                       "https://alca.example.test:8443/")
        for text in ["", "https://", "http://alca.example.test", "file:///tmp/index.html",
                     "https://alca.example.test/login", "https://alca.example.test?x", "https://alca.example.test#",
                     "https://a:b@alca.example.test", "https://alca.example.test@other.test",
                     "https://alca.example.test.", "https://alca..test", "https://example.test:0",
                     "https://alca.example.test:0443", "https://alca.example.test:65536",
                     "https://alca.example.test:", "https://%61lca.example.test", "https://127.0.0.1",
                     "https://alca.example.test\n", "https://-alca.test", "https://*.test",
                     "https://alca.example.test\\@other.test", "https://alca.example.test//"] {
            XCTAssertNil(HostPolicy(text), text)
        }
    }

    func testExactOriginAndResponseCheck() {
        for path in ["https://ALCA.EXAMPLE.TEST:443/r/one?filter=new#view",
                     "https://alca.example.test/?redirect=https://other.test/"] {
            let url = URL(string: path)
            XCTAssertTrue(policy.permitsResponse(url, mainFrame: true))
            XCTAssertEqual(policy.decide(url, destination: .main, source: nil, sourceIsMain: true,
                                         clicked: false, method: "GET"), .allow)
            XCTAssertFalse(policy.permitsResponse(url, mainFrame: false))
        }
        for raw in ["https://alca.example.test.evil.test", "https://other.example.test",
                    "https://alca.example.test:8443", "http://alca.example.test", "https://user@alca.example.test",
                    "https://alca.example.test.", "https://%61lca.example.test", "data:text/plain,hi"] {
            let url = URL(string: raw)
            XCTAssertFalse(policy.permitsResponse(url, mainFrame: true), raw)
            XCTAssertEqual(policy.decide(url, destination: .main, source: policy.home, sourceIsMain: true,
                                          clicked: false, method: "GET"), .block, raw)
        }
        XCTAssertFalse(policy.permitsResponse(nil, mainFrame: true))
    }

    func testExternalLinkRequiresDirectGestureAndTrustedMainSource() {
        let url = URL(string: "https://external.test:8443/doc?q=private#section")!
        for destination in [Destination.main, .newWindow] {
            XCTAssertEqual(policy.decide(url, destination: destination, source: policy.home,
                                         sourceIsMain: true, clicked: true, method: "GET"),
                           .confirmExternal("https://external.test:8443"))
        }
        for (source, main, click, method) in [(policy.home,true,false,"GET"),(policy.home,false,true,"GET"),
                                             (url,true,true,"GET"),(policy.home,true,true,"POST")] {
            XCTAssertEqual(policy.decide(url, destination: .main, source: source, sourceIsMain: main,
                                          clicked: click, method: method), .block)
        }
        XCTAssertEqual(policy.decide(url, destination: .main, source: nil, sourceIsMain: true,
                                     clicked: true, method: "GET"), .block)
        XCTAssertEqual(policy.decide(URL(string: "http://external.test"), destination: .main,
                                     source: policy.home, sourceIsMain: true, clicked: true,
                                     method: "GET"), .confirmExternal("http://external.test"))
    }

    func testNoPopupFrameOrCustomSchemeEscape() {
        for raw in ["about:blank", "file:///Users/test/private", "javascript:alert(1)",
                    "data:text/html,x", "alca://room/1", "mailto:user@example.test",
                    "https://name:password@external.test", "https://alca.example.test"] {
            XCTAssertEqual(policy.decide(URL(string: raw), destination: .newWindow, source: policy.home,
                                          sourceIsMain: true, clicked: true, method: "GET"), .block)
        }
        for target in [policy.home, URL(string: "https://external.test")!] {
            XCTAssertEqual(policy.decide(target, destination: .subframe, source: policy.home,
                                          sourceIsMain: true, clicked: true, method: "GET"), .block)
        }
    }
}
