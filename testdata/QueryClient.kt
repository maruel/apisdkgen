// Exercises typed URL queries independently of JSON bodies and SSE responses.
package querycheck

import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking

fun main(args: Array<String>) = runBlocking {
    val http = okhttp3.OkHttpClient()
    val client = ApiClient(baseURL = args[0], tokenProvider = { "fixture" }, httpClient = http)
    try {
        val query = testQueryInputQuery(limit = 0, unread = false, text = "a +&雪", ids = "a,b", maybe = null, extra = "ignored")
        check(client.list("full", query).kind == "listed")
        check(client.list("blank", query.copy(text = "")).kind == "listed")
        check(client.list("empty", testQueryInputQuery(extra = "ignored")).kind == "listed")
        check(client.update(query, testSDKEvent(kind = "request"), mapOf("X-Test" to "expected")).kind == "listed")
        check(client.emptyPost().kind == "listed")
        check(client.overrideHeaders(testSDKEvent(kind = "request"), mapOf(
            "accept" to "application/vnd.fixture.response+json",
            "content-type" to "application/vnd.fixture.request+json",
            "x-request-id" to "caller id",
            "idempotency-key" to "\"caller key\"",
            "authorization" to "Bearer ignored",
        )).kind == "listed")
        check(client.reuse(query, testQueryInput(limit = null, unread = null, text = null, ids = null, extra = "body")).kind == "listed")
        check(client.rootArray().isEmpty())
        check(client.queryOnlyEmpty(testStructOnlyQueryQuery()).kind == "listed")
        check(client.queryOnlyValue(testStructOnlyQueryQuery(since = "x")).kind == "listed")
        check(client.rootBytesHeaders(mapOf("X-Test" to "expected")).contentEquals(byteArrayOf(0,1,-1)))
        check(client.rootBytes(byteArrayOf(0,1,-1)).contentEquals(byteArrayOf(0,1,-1)))
        val nestedBytes = client.rootNestedBytes(listOf(byteArrayOf(0,1,-1), byteArrayOf()))
        check(nestedBytes.size == 2 && nestedBytes[0].contentEquals(byteArrayOf(0,1,-1)) && nestedBytes[1].isEmpty())
        val mappedBytes = client.rootBytesMap(mapOf("x" to byteArrayOf(0,1,-1), "empty" to byteArrayOf()))
        check(mappedBytes.size == 2 && mappedBytes["x"]?.contentEquals(byteArrayOf(0,1,-1)) == true && mappedBytes["empty"]?.isEmpty() == true)
        check(client.rootList(emptyList()) == emptyList<Int>() && client.rootMap(emptyMap()) == emptyMap<String, Int>())
        try {
            client.rateLimited()
            error("rate limit was not rejected")
        } catch (e: ApiException) {
            check(e.statusCode == 429 && e.code == testGeneratedErrorCode.Other("UNKNOWN") && e.message == "rate limit exceeded\n" && e.retryAfter == "7" && Regex("[A-Za-z0-9_-]{22}").matches(e.requestId ?: ""))
        }
        try {
            client.failed(mapOf("x-request-id" to "caller id"))
            error("error response was not rejected")
        } catch (e: ApiException) {
            check(e.statusCode == 400 && e.code == testGeneratedErrorCode.BadRequest && e.message == "bad item" && e.details?.get("id") == kotlinx.serialization.json.JsonPrimitive("x") && e.retryAfter == null && !e.requestId.isNullOrEmpty() && e.requestId != "caller id")
        }
        val body: ErrorResponse = ErrorResponse(error = ErrorDetails(code = testGeneratedErrorCode.BadRequest, message = "", request_id = "r"))
        check(body.details == null && body.error.request_id == "r")
        check(client.events(query).first().kind == "listed")
        check(client.eventsReconnecting(query).first().kind == "listed")
        check(client.namedEvents(query).first().kind == "listed")
        check(client.namedEventsReconnecting(query).first().kind == "listed")
        check(client.stream("/events/empty", method = "POST") { it }.first() == "listed")
        check(client.stream("/events/json", method = "POST", body = """{"kind":"request"}""") { it }.first() == "listed")
        check(client.stream("/events/write", method = "POST", body = """{"kind":"request"}""",
            headers = mapOf("content-type" to "application/vnd.fixture.request+json")) { it }.first() == "listed")
    } finally {
        http.dispatcher.executorService.shutdown()
        http.connectionPool.evictAll()
    }
}
