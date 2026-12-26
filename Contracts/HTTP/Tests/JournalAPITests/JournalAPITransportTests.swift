import Foundation
import Testing
import OpenAPIRuntime
@testable import JournalAPI

@Suite("Journal API transport")
struct JournalAPITransportTests {
    @Test("audio stories isolate the original and confirmed recording")
    func audioStoryRequestAndLimits() async throws {
        let id = UUID().uuidString.lowercased()
        let recorder = RequestRecorder()
        let client = Client(serverURL: URL(string: "https://api.journal.example")!, transport: JournalAPITransport { request in
            await recorder.record(request)
            return .init(statusCode: 200, headers: [.init(name: "Content-Type", value: "application/json")],
                body: .data(Data(#"{"id":"\#(id)","state":"queued","expiresAt":"2026-12-22T00:00:00Z"}"#.utf8)))
        })
        _ = try await client.createJournalAudioStory(headers: .init(xTellyouwhatRequestID: id),
            body: .json(.init(requestID: id, consentVersion: "2026-12-22.2", stage: .script, phrases: ["天亮了。", "再睡会儿。"], paragraphs: [.init(through: 2, mood: 4)])))
        let request = try #require(await recorder.request)
        #expect(request.path == "/v1/journal/audio-stories")
        let body = try #require(JSONSerialization.jsonObject(with: request.body) as? [String: Any])
        #expect(Set(body.keys) == ["requestID", "consentVersion", "stage", "phrases", "paragraphs"])
        let segment = Components.Schemas.AudioStorySegment(through: 2, title: "清晨", text: "再睡会儿。", direction: "轻声", ambience: "", sound: "", anchor: "")
        _ = try await client.createJournalAudioStory(headers: .init(xTellyouwhatRequestID: id),
            body: .json(.init(requestID: id, consentVersion: "2026-12-22.2", stage: .audio,
                              script: .init(voiceID: "synthetic", delivery: "平静", segments: [segment]), weights: [4, 5])))
        let confirmed = try #require(await recorder.request)
        let recording = try #require(JSONSerialization.jsonObject(with: confirmed.body) as? [String: Any])
        #expect(Set(recording.keys) == ["requestID", "consentVersion", "stage", "script", "weights"])
        #expect(!String(decoding: confirmed.body, as: UTF8.self).contains("天亮了"))
        #expect(JournalAPIBodyLimits.request(method: "POST", path: confirmed.path, operationID: Operations.CreateJournalAudioStory.id, fallback: 9) == 2 * 1024 * 1024)
        #expect(JournalAPIBodyLimits.request(method: "POST", path: confirmed.path + "/other", operationID: Operations.CreateJournalAudioStory.id, fallback: 9) == 9)
        let operation = Operations.GetJournalAudioStoryResult.id
        let path = "/v1/journal/audio-stories/\(id)/result"
        #expect(JournalAPIBodyLimits.response(method: "GET", path: path, operationID: operation, status: 200) == 43 * 1024 * 1024)
        for route in [path + "?owner=x", path.uppercased(), path + "/more", "/v1/journal/audio-stories/no/result"] {
            #expect(JournalAPIBodyLimits.response(method: "GET", path: route, operationID: operation, status: 200) == JournalAPIBodyLimits.ordinaryResponse)
        }
        #expect(JournalAPIBodyLimits.response(method: "GET", path: path, operationID: operation, status: 403) == JournalAPIBodyLimits.ordinaryResponse)
    }

    @Test("durable voice task binds the generated route, digest and bounded payload")
    func voiceOrganizationRequestAndLimits() async throws {
        let id = UUID().uuidString.lowercased()
        let hash = String(repeating: "a", count: 64)
        let recorder = RequestRecorder()
        let client = Client(serverURL: URL(string: "https://api.journal.example")!, transport: JournalAPITransport { request in
            await recorder.record(request)
            return .init(statusCode: 200, headers: [.init(name: "Content-Type", value: "application/json")],
                body: .data(Data(#"{"id":"\#(id)","inputSHA256":"\#(hash)","state":"queued","revision":1,"expiresAt":"2026-11-11T00:00:00Z"}"#.utf8)))
        })
        _ = try await client.createJournalVoiceOrganization(headers: .init(xTellyouwhatRequestID: id),
            body: .json(.init(requestID: id, inputSHA256: hash, plan: Data("synthetic".utf8).base64EncodedString())))
        let request = try #require(await recorder.request)
        #expect(request.path == "/v1/journal/voice/organizations")
        let body = try #require(JSONSerialization.jsonObject(with: request.body) as? [String: String])
        #expect(body["inputSHA256"] == hash)
        #expect(Set(body.keys) == ["requestID", "inputSHA256", "plan"])
        let operation = Operations.GetJournalVoiceOrganization.id
        let route = "/v1/journal/voice/organizations/" + id
        #expect(JournalAPIBodyLimits.response(method: "GET", path: route, operationID: operation, status: 200) == 8 * 1024 * 1024)
        for path in [route + "/other", "/v1/journal/voice/organizations/not-a-task", route + "?all=true"] {
            #expect(JournalAPIBodyLimits.response(method: "GET", path: path, operationID: operation, status: 200) == JournalAPIBodyLimits.ordinaryResponse)
        }
        #expect(JournalAPIBodyLimits.response(method: "GET", path: route, operationID: operation, status: 503) == JournalAPIBodyLimits.ordinaryResponse)
        #expect(JournalAPIBodyLimits.request(method: "POST", path: route, operationID: Operations.CreateJournalVoiceOrganization.id, fallback: 100) == 100)
    }

    @Test("generated organizer request owns the route, headers, and JSON body")
    func generatedOrganizerRequest() async throws {
        let requestID = UUID()
        let recorder = RequestRecorder()
        let transport = JournalAPITransport { request in
            await recorder.record(request)
            return JournalAPIHTTPResponse(
                statusCode: 202,
                headers: [.init(name: "Content-Type", value: "application/json")],
                body: .data(Data(#"{"id":"\#(requestID.uuidString.lowercased())","state":"queued","expiresAt":"2026-12-01T00:00:00Z"}"#.utf8))
            )
        }
        let client = Client(
            serverURL: URL(string: "https://api.journal.example")!,
            transport: transport
        )
        let input = try JSONDecoder().decode(
            Components.Schemas.OrganizeRequest.self,
            from: Data(#"{"requestID":"\#(requestID.uuidString.lowercased())","contractVersion":"journal-organize-v1","contentHash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","title":"今天","body":"记录正文","existingTags":[],"rejectedTagNames":[],"books":[]}"#.utf8)
        )

        _ = try await client.createJournalMetadataJob(
            headers: .init(xTellyouwhatRequestID: requestID.uuidString.lowercased()),
            body: .json(.init(organization: input))
        )

        let request = try #require(await recorder.request)
        #expect(request.operationID == Operations.CreateJournalMetadataJob.id)
        #expect(request.method == "POST")
        #expect(request.path == "/v1/journal/metadata-jobs")
        #expect(request.header(named: "X-Tellyouwhat-Request-ID") == requestID.uuidString.lowercased())
        #expect(!request.body.isEmpty)
    }

    @Test("ordinary organization carries optional inspiration without changing the request")
    func organizationInspiration() throws {
        let response = #"""
        {
          "requestID":"19be2f9e-bd92-4699-b561-e3816092114c",
          "contentHash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
          "analysisVersion":"synthetic","tags":[],"existingBookRecommendations":[],"newBookSuggestions":[],
          "quota":{"dailyTokensRemaining":10,"monthlyTokensRemaining":80,"available":true}
        }
        """#
        let decoder = JSONDecoder()
        let plain = try decoder.decode(Components.Schemas.OrganizeResponse.self, from: Data(response.utf8))
        #expect(plain.inspiration == nil)

        let suggestion = #"""
        {"followups":[{"sourceQuote":"阳台种下了柠檬籽。","question":"阳台的柠檬籽发芽了吗？",
          "afterDays":14,"untilDays":45,"theme":"nature"}],"highlights":[]}
        """#
        let enriched = response.dropLast() + ",\"inspiration\":" + suggestion + "}"
        let result = try decoder.decode(Components.Schemas.OrganizeResponse.self, from: Data(enriched.utf8))
        let inspiration = try #require(result.inspiration)
        let followup = try #require(inspiration.followups.first)
        #expect(followup.sourceQuote == "阳台种下了柠檬籽。")
        #expect(followup.question == "阳台的柠檬籽发芽了吗？")
        #expect(followup.afterDays == 14 && followup.untilDays == 45)
        #expect(followup.theme.rawValue == "nature")
        #expect(inspiration.highlights.isEmpty)
    }

    @Test("image generation sends business material without provider instructions")
    func illustrationRequestContainsOnlyBrief() async throws {
        let id = UUID().uuidString.lowercased()
        let recorder = RequestRecorder()
        let client = Client(serverURL: URL(string: "https://api.journal.example")!, transport: JournalAPITransport { request in
            await recorder.record(request)
            return .init(statusCode: 200, headers: [.init(name: "Content-Type", value: "application/json")],
                body: .data(Data(#"{"id":"\#(id)","versionID":"\#(id)","state":"queued","revision":1,"expiresAt":"2026-11-01T00:00:00Z"}"#.utf8)))
        })
        _ = try await client.createJournalIllustration(headers: .init(xTellyouwhatRequestID: id),
            body: .json(.init(requestID: id, versionID: id,
                brief: .init(title: "河边", details: [.init(kind: .subject, text: "小狗"), .init(kind: .style, text: "油画")]),
                consentRevision: "2026-09-27")))
        let request = try #require(await recorder.request)
        let body = try #require(JSONSerialization.jsonObject(with: request.body) as? [String: Any])
        #expect(request.path == "/v1/journal/illustrations")
        #expect(Set(body.keys) == ["requestID", "versionID", "brief", "consentRevision"])
        let brief = try #require(body["brief"] as? [String: Any])
        #expect(brief["title"] as? String == "河边")
        #expect(body["prompt"] == nil && body["instructions"] == nil && body["model"] == nil)
    }

    @Test("post-organization combines requested metadata without book context")
    func postOrganizationRequestCombinesDerivedMetadata() async throws {
        let id = UUID().uuidString.lowercased()
        let hash = String(repeating: "a", count: 64)
        let recorder = RequestRecorder()
        let client = Client(serverURL: URL(string: "https://api.journal.example")!, transport: JournalAPITransport { request in
            await recorder.record(request)
            return .init(statusCode: 202, headers: [.init(name: "Content-Type", value: "application/json")],
                body: .data(Data(#"{"id":"\#(id)","state":"queued","expiresAt":"2026-12-01T00:00:00Z"}"#.utf8)))
        })
        _ = try await client.createJournalMetadataJob(headers: .init(xTellyouwhatRequestID: id),
            body: .json(.init(postOrganization: .init(requestID: id, contentHash: hash, title: "河边", body: "小狗在河边散步。",
                generateTitle: true, illustrationSuggestionsEnabled: true))))
        let request = try #require(await recorder.request)
        let body = try #require(JSONSerialization.jsonObject(with: request.body) as? [String: Any])
        #expect(request.path == "/v1/journal/metadata-jobs")
        let input = try #require(body["postOrganization"] as? [String: Any])
        #expect(Set(input.keys) == ["requestID", "contentHash", "title", "body", "generateTitle", "illustrationSuggestionsEnabled"])
    }

    @Test("generated activation request has no compatibility body")
    func generatedActivationRequest() async throws {
        let requestID = UUID()
        let recorder = RequestRecorder()
        let transport = JournalAPITransport { request in
            await recorder.record(request)
            return JournalAPIHTTPResponse(
                statusCode: 200,
                headers: [.init(name: "Content-Type", value: "application/json")],
                body: .data(Data(#"{"status":"active","expiresAt":"2026-09-01T00:00:00Z"}"#.utf8))
            )
        }
        let client = Client(
            serverURL: URL(string: "https://api.journal.example")!,
            transport: transport
        )

        _ = try await client.activateDevelopmentEntitlement(headers: .init(
            xTellyouwhatRequestID: requestID.uuidString.lowercased(),
            xTellyouwhatDevActivation: "development-secret"
        ))

        let request = try #require(await recorder.request)
        #expect(request.operationID == Operations.ActivateDevelopmentEntitlement.id)
        #expect(request.body.isEmpty)
    }

    @Test("read-aloud limits require the generated operation and exact safe route")
    func readAloudBodyBoundaries() {
        let id = UUID().uuidString.lowercased()
        let path = "/v1/journal/read-aloud/syntheses/\(id)/events"
        let operation = Operations.StreamJournalReadAloudSynthesis.id
        #expect(JournalAPIBodyLimits.isReadAloudStream(method: "GET", path: path + "?after=2", operationID: operation))
        for route in [path + "/", path.replacingOccurrences(of: id, with: "../voices"), path.uppercased(), path + "/other"] {
            #expect(!JournalAPIBodyLimits.isReadAloudStream(method: "GET", path: route, operationID: operation))
        }
        #expect(!JournalAPIBodyLimits.isReadAloudStream(method: "POST", path: path, operationID: operation))
        #expect(!JournalAPIBodyLimits.isReadAloudStream(method: "GET", path: path, operationID: "other"))
        let catalog = Operations.GetJournalReadAloudVoices.id
        #expect(JournalAPIBodyLimits.response(method: "GET", path: "/v1/journal/read-aloud/voices", operationID: catalog, status: 200) == 32 * 1024 * 1024)
        #expect(JournalAPIBodyLimits.response(method: "GET", path: "/v1/journal/read-aloud/voices", operationID: catalog, status: 503) == JournalAPIBodyLimits.ordinaryResponse)
        #expect(JournalAPIBodyLimits.response(method: "GET", path: "/v1/journal/read-aloud/voices/other", operationID: catalog, status: 200) == JournalAPIBodyLimits.ordinaryResponse)
    }

    @Test("catalog validators keep HTTP quotes and reject decoded control characters")
    func catalogValidatorHeader() async throws {
        let recorder = RequestRecorder()
        let client = Client(serverURL: URL(string: "https://api.journal.example")!, transport: JournalAPITransport { request in
            await recorder.record(request)
            return .init(statusCode: 304, headers: [.init(name: "ETag", value: "\"catalog\""), .init(name: "Cache-Control", value: "public, max-age=14400")], body: .data(Data()))
        })
        for tag in ["\"catalog\"", "W/\"catalog\"", "\"literal%22\""] {
            _ = try await client.getJournalReadAloudVoices(headers: .init(ifNoneMatch: tag))
            let request = try #require(await recorder.request)
            #expect(request.header(named: "If-None-Match") == tag)
        }
        do {
            _ = try await client.getJournalReadAloudVoices(headers: .init(ifNoneMatch: "\"catalog\r\nX-Injected: true\""))
            Issue.record("control characters accepted in entity tag")
        } catch {}
        let calls = await recorder.requests
        #expect(calls.count == 3)
    }

    @Test("written events bind the canonical task ID and resume cursor")
    func writtenEvents() async throws {
        let id = UUID().uuidString.lowercased()
        let recorder = RequestRecorder()
        let client = Client(serverURL: URL(string: "https://api.journal.example")!, transport: JournalAPITransport { request in
            await recorder.record(request)
            return .init(statusCode: 200, headers: [.init(name: "Content-Type", value: "text/event-stream")],
                         body: .data(Data("data: {}\n\n".utf8)))
        })
        let response = try await client.streamJournalWrittenOrganization(path: .init(taskID: id),
            query: .init(after: 13), headers: .init(xTellyouwhatRequestID: id))
        _ = try response.ok.body.textEventStream
        let request = try #require(await recorder.request)
        let path = "/v1/journal/voice/organizations/\(id)/events"
        #expect(request.path == path + "?after=13")
        #expect(JournalAPIBodyLimits.isWrittenStream(method: request.method, path: request.path, operationID: request.operationID))
        for invalid in [path + "?after=-1", path + "?after=01", path + "?after=0&a=1", path + "/extra"] {
            #expect(!JournalAPIBodyLimits.isWrittenStream(method: "GET", path: invalid, operationID: request.operationID))
        }
        #expect(!JournalAPIBodyLimits.isReadAloudStream(method: "GET", path: path, operationID: request.operationID))
    }

    @Test("generated speech stream keeps the byte cursor and pulls the body lazily")
    func speechBodyBackpressure() async throws {
        let id = UUID().uuidString.lowercased()
        let recorder = RequestRecorder(), counter = PullCounter()
        let client = Client(serverURL: URL(string: "https://api.journal.example")!, transport: JournalAPITransport { request in
            await recorder.record(request)
            return .init(statusCode: 200, headers: [.init(name: "Content-Type", value: "text/event-stream")],
                         body: .httpBody(HTTPBody(PullSequence(counter: counter), length: .unknown, iterationBehavior: .single)))
        })
        let output = try await client.streamJournalReadAloudSynthesis(path: .init(synthesisID: id), query: .init(after: 16_384), headers: .init(xTellyouwhatRequestID: id))
        let callsBeforeReading = await counter.calls
        #expect(callsBeforeReading == 0)
        let request = try #require(await recorder.request)
        #expect(request.method == "GET")
        #expect(request.path == "/v1/journal/read-aloud/syntheses/\(id)/events?after=16384")
        #expect(request.body.isEmpty)
        let body = try output.ok.body.textEventStream
        var iterator = body.makeAsyncIterator()
        let first = try await iterator.next()
        #expect(first == ArraySlice("data: first\n\n".utf8))
        let callsAfterReading = await counter.calls
        #expect(callsAfterReading == 1)
    }
}

private actor RequestRecorder {
    private(set) var requests: [JournalAPIHTTPRequest] = []

    var request: JournalAPIHTTPRequest? {
        requests.last
    }

    func record(_ request: JournalAPIHTTPRequest) {
        requests.append(request)
    }
}


private actor PullCounter {
    private(set) var calls = 0
    func pull() -> ArraySlice<UInt8>? {
        calls += 1
        return calls == 1 ? ArraySlice("data: first\n\n".utf8) : nil
    }
}

private struct PullSequence: AsyncSequence, Sendable {
    typealias Element = ArraySlice<UInt8>
    let counter: PullCounter
    struct AsyncIterator: AsyncIteratorProtocol {
        let counter: PullCounter
        mutating func next() async throws -> Element? { await counter.pull() }
    }
    func makeAsyncIterator() -> AsyncIterator { .init(counter: counter) }
}
