// Exercises generated Swift stream parsing, dispatch, reconnect and cancellation.
import Foundation

@main private struct SSEStreamTest {
    static func main() async throws {
        let client = ApiClient(baseURL: "https://example.test")
        var policy = SSEBackoff()
        precondition([policy.nextDelay(), policy.nextDelay(), policy.nextDelay()] == [500_000_000, 750_000_000, 1_125_000_000])
        for _ in 0..<40 { _ = policy.nextDelay() }
        precondition(policy.nextDelay() == 4_000_000_000)
        policy.reset()
        precondition(policy.nextDelay() == 500_000_000)
        var ready = 0
        var framed: [String] = []
        for try await event in client.events(cursor: "framing", onReady: { ready += 1 }) {
            framed.append(event.kind)
        }
        precondition(framed == ["bom", "雪", "last"] && ready == 1, "Frame boundaries must preserve dispatch")
        precondition(Transport.task?.state != .suspended, "EOF must release the response task")
        var plain: [String] = []
        do {
            for try await event in client.plainEvents(cursor: "plain") { plain.append(event.kind) }
            preconditionFailure("Plain stream swallowed malformed data")
        } catch is DecodingError { }
        precondition(plain == ["雪"], "Plain streams frame multiline data and terminate on decode failures")
        var afterEOF = client.plainEventsReconnecting(cursor: "plain-reconnect").makeAsyncIterator()
        let resumed = try await afterEOF.next()
        precondition(resumed?.kind == "after-eof" && Transport.reconnectCount == 2, "Clean EOF must reconnect")
        let malformedCount = Transport.requests.count
        var strict = client.plainEventsReconnecting(cursor: "plain").makeAsyncIterator()
        let validFirst = try await strict.next()
        precondition(validFirst?.kind == "雪")
        do { _ = try await strict.next(); preconditionFailure("Reconnecting plain stream swallowed malformed data") }
        catch is DecodingError { }
        precondition(Transport.requests.count == malformedCount + 1)
        for named in [false, true] {
            let before = Transport.requests.count
            var rejected = (named ? client.eventsReconnecting(cursor: "http-error") : client.plainEventsReconnecting(cursor: "http-error")).makeAsyncIterator()
            do { _ = try await rejected.next(); preconditionFailure("HTTP rejection was swallowed") }
            catch let error as ApiError {
                // Without an echoed X-Request-ID, the error reports the sent one.
                let sent = Transport.requests.last?.value(forHTTPHeaderField: "X-Request-ID")
                precondition(!named && error.statusCode == 503 && error.retryAfter == "7" && sent?.count == 22 && error.requestId == sent)
            }
            catch let error as URLError { precondition(named && error.code == .badServerResponse) }
            precondition(Transport.requests.count == before + 1, "HTTP rejection must be terminal")
            precondition(Transport.requests.last?.value(forHTTPHeaderField: "X-Request-ID")?.count == 22, "SSE requests must send X-Request-ID")
        }
        var echoed = client.plainEvents(cursor: "http-error-echo").makeAsyncIterator()
        do { _ = try await echoed.next(); preconditionFailure("HTTP rejection was swallowed") }
        catch let error as ApiError { precondition(error.requestId == "server-id", "The echoed X-Request-ID must win") }
        var plainRecovered = client.plainEventsReconnecting(cursor: "transport-plain").makeAsyncIterator()
        let plainValue = try await plainRecovered.next()
        precondition(plainValue?.kind == "recovered" && Transport.attempts["transport-plain"] == 2)
        Transport.requests.removeAll()
        var controls: [String] = []
        var iterator = client.eventsReconnecting(cursor: "normal",
            onCheckpoint: { controls.append("checkpoint:\($0.cursor)") },
            onStats: { controls.append("stats:\($0.kind)") },
            onReset: { controls.append("reset:\($0.bootstrapURL)") },
            onHistoryError: { controls.append("error:\($0.message)") },
            onReady: { controls.append("ready") }).makeAsyncIterator()
        precondition(Transport.requests.isEmpty, "Opening a stream must not start a producer")
        let first = try await iterator.next()
        precondition(first?.kind == "one")
        let readCount = Transport.byteReads
        try await _Concurrency.Task.sleep(nanoseconds: 30_000_000)
        precondition(Transport.byteReads == readCount, "Slow consumers must stop reads losslessly")
        for expected in ["two", "three", "four"] {
            let event = try await iterator.next()
            precondition(event?.kind == expected)
        }
        precondition(controls == ["checkpoint:c1", "stats:stats", "reset:/bootstrap", "error:recover", "ready"])
        precondition(Transport.requests.map { $0.value(forHTTPHeaderField: "Last-Event-ID") } == [nil, "c1", "id-only", ""])
        let initialIDs: [String?] = ["seed", "", nil]
        var order: [String] = []
        for seed in initialIDs {
            var isolated: AsyncThrowingStream<testSDKEvent, Swift.Error>.Iterator? = client.eventsReconnecting(cursor: "cursor-isolation", lastEventID: seed, onEventID: { order.append("id:\($0)") }).makeAsyncIterator()
            let event = try await isolated?.next()
            precondition(event?.kind == "isolation")
            order.append("message")
            isolated = nil
        }
        precondition(Transport.requests.suffix(3).map { $0.value(forHTTPHeaderField: "Last-Event-ID") } == initialIDs)
        precondition(order == ["id:observed", "message", "id:observed", "message", "id:observed", "message"])
        for mode in ["large", "escaped"] {
            var large = client.events(cursor: mode).makeAsyncIterator()
            let event = try await large.next()
            let expected = mode == "large" ? String(repeating: "x", count: 9 * 1024 * 1024) : String(repeating: "<", count: 2 * 1024 * 1024)
            precondition(event?.text == expected, "Large event must be delivered without truncation")
        }
        let limited = ApiClient(baseURL: "https://example.test", maxSSEEventBytes: 4096)
        for mode in ["large", "oversized"] {
            let count = Transport.requests.count
            var oversized = limited.eventsReconnecting(cursor: mode).makeAsyncIterator()
            do { _ = try await oversized.next(); preconditionFailure("Explicit size limit was ignored") }
            catch let error as URLError { precondition(error.code == .dataLengthExceedsMaximum) }
            precondition(Transport.requests.count == count + 1, "Size rejection must be terminal")
        }
        for reconnect in [false, true] {
            let before = Transport.requests.count
            var malformed = (reconnect ? client.eventsReconnecting(cursor: "malformed") : client.events(cursor: "malformed")).makeAsyncIterator()
            do { _ = try await malformed.next(); preconditionFailure("Malformed control without callback was swallowed") }
            catch is DecodingError { }
            precondition(Transport.requests.count == before + 1, "Malformed controls must be terminal")
        }
        var recovered = client.eventsReconnecting(cursor: "transport").makeAsyncIterator()
        let value = try await recovered.next()
        precondition(value?.kind == "recovered" && Transport.transportCount == 2)
        var failingRead = client.events(cursor: "read-failure").makeAsyncIterator()
        let beforeFailure = try await failingRead.next()
        precondition(beforeFailure?.kind == "before-failure")
        do { _ = try await failingRead.next(); preconditionFailure("Read failure did not terminate iteration") }
        catch { precondition(Transport.task?.state != .suspended, "Read failure must release the task") }
        try await consumeOne(client)
        precondition(Transport.task?.state != .suspended, "Stopping consumption must release the response task")
        let opening = _Concurrency.Task {
            var pending = client.events(cursor: "opening").makeAsyncIterator()
            _ = try await pending.next()
        }
        await Transport.openStarted.wait()
        opening.cancel()
        await Transport.releaseOpen.signal()
        do { _ = try await opening.value; preconditionFailure("Cancelled open delivered a value") }
        catch { precondition(Transport.task?.state != .suspended, "Pre-install cancellation must cancel the returned task") }
        let blocked = _Concurrency.Task {
            var idle = client.events(cursor: "idle").makeAsyncIterator()
            _ = try await idle.next()
        }
        await Transport.readStarted.wait()
        blocked.cancel()
        _ = await blocked.result
        precondition(Transport.task?.state != .suspended, "Cancellation must cancel the response task")
        let retrying = _Concurrency.Task {
            var iterator = client.plainEventsReconnecting(cursor: "backoff").makeAsyncIterator()
            _ = try await iterator.next()
        }
        await Transport.backoffEOF.wait()
        retrying.cancel()
        do { _ = try await retrying.value; preconditionFailure("Cancellation during backoff was swallowed") }
        catch is CancellationError { }
        precondition(Transport.attempts["backoff"] == 1, "Cancellation during backoff reconnected")
        print("PASS: generated Swift lossless pull, typed controls, ID-only/empty reset, EOF/transport reconnect, terminal decode and cancellation")
    }

    private static func consumeOne(_ client: ApiClient) async throws {
        var iterator: AsyncThrowingStream<testSDKEvent, Swift.Error>.Iterator? = client.events(cursor: "framing").makeAsyncIterator()
        _ = try await iterator?.next()
        iterator = nil
    }
}
