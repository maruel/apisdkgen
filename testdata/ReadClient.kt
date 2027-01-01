// Checks negotiated and legacy responses through the generated Kotlin SDK.
package readcheck

import kotlinx.coroutines.runBlocking
import kotlin.time.Duration.Companion.milliseconds

fun main(args: Array<String>) = runBlocking {
    val http = okhttp3.OkHttpClient()
    try {
        val client = ApiClient(args[0], httpClient = http, preferProtobuf = true)
        val expected = ApiClient(args[0], httpClient = http).readStats("default")
        check(client.ordinary() == expected)
        check(client.readStats("legacy") == expected)
        val binary = client.readStats("binary")
        val maximum = "18446744073709551615"
        val first = binary.items.first()
        val last = binary.items.last()
        check(last.escaped == "\$id\"\\\u0001")
        check(first.owner == maximum && first.parent == "0" && first.alternate == maximum)
        check(first.related == listOf("0", maximum))
        check(last.owner == "0" && last.parent == null && last.alternate == null && last.related.isEmpty())
        check(binary.items.first().delta == Long.MIN_VALUE && binary.items.last().delta == 0L)
        check(binary == expected && binary.items.first().at.toEpochMilliseconds() == -1234L)
        check(binary.items.first().took == 1501.milliseconds)
        check(binary.items.last().at.toEpochMilliseconds() == 0L && binary.items.last().took.inWholeMilliseconds == 0L)
        check(client.readStats("official") == client.readStats("official-json"))
        for (mode in args.drop(1)) {
            try {
                client.readStats(mode)
                error("accepted $mode")
            } catch (e: java.io.IOException) {
                if (mode.startsWith("header-")) {
                    check(e.message == "Invalid Protobuf-Message header, expected readsdk.v1.testReadings") { "$mode: $e" }
                }
            }
        }
        val empty = client.readStats("empty")
        check(empty.items.isEmpty() && empty.warning == null)
        try {
            client.readStats("truncated")
            error("accepted truncated message")
        } catch (_: java.io.IOException) {}
        check(client.readStats("large") == expected)
        try {
            client.readStats("error")
            error("accepted error")
        } catch (e: ApiException) {
            check(e.statusCode == 400 && e.message == "invalid")
        }
    } finally {
        http.dispatcher.executorService.shutdown()
        http.connectionPool.evictAll()
    }
}
