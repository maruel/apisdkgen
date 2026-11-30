// Documentation registry and SDK output generation methods.

package apisdkgen

import (
	"cmp"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"go/doc/comment"
	"html"
	"maps"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode"

	"github.com/maruel/apisdkgen/apispec"
)

// docRegistry holds parsed documentation extracted from Go source files.
type docRegistry[C ~string] struct {
	cfg        *apispec.Config[C]
	typeDoc    map[string]string            // Go type name → doc comment text
	typeFile   map[string]string            // Go type name → source filename (e.g. "events.go")
	fieldDoc   map[string]map[string]string // Go type name → Go field name → doc comment text
	aliases    []aliasInfo                  // named-string types with their constants
	aliasNames map[string]struct{}          // set of alias type names for all target languages
	// storage is the format of a storage schema, or empty for SDK outputs.
	storage apispec.Format
}

// schemaRef returns the JSON Schema reference to the definition of a named
// type: a component schema of the OpenAPI document or a storage $defs entry.
func (d *docRegistry[C]) schemaRef(name string) string {
	if d.storage != "" {
		return defsRefPrefix + name
	}
	return schemaRefPrefix + name
}

// addConfiguredErrorCodeAlias makes the API-owned error-code type available to
// SDK generation even when it is declared outside the DTO source directory.
func (d *docRegistry[C]) addConfiguredErrorCodeAlias() error {
	if len(d.cfg.ErrorCodes) == 0 {
		return nil
	}
	t := reflect.TypeFor[C]()
	if t.Kind() != reflect.String || t.PkgPath() == "" {
		return fmt.Errorf("error-code type %s must be a named string type", t)
	}
	constants := make([]aliasConstant, len(d.cfg.ErrorCodes))
	for i := range d.cfg.ErrorCodes {
		code := d.cfg.ErrorCodes[i].Code
		constants[i] = aliasConstant{
			name:  t.Name() + snakeToPascal(string(code)),
			value: string(code),
		}
	}
	for i := range d.aliases {
		if d.aliases[i].name == t.Name() {
			d.aliases[i].constants = constants
			return nil
		}
	}
	d.aliases = append(d.aliases, aliasInfo{name: t.Name(), constants: constants})
	d.aliasNames[t.Name()] = struct{}{}
	if d.typeDoc[t.Name()] == "" {
		d.typeDoc[t.Name()] = "ErrorCode is a machine-readable API error identifier."
	}
	slices.SortFunc(d.aliases, func(a, b aliasInfo) int {
		return strings.Compare(a.name, b.name)
	})
	return nil
}

func (d *docRegistry[C]) errorCodeTypeName() string {
	if len(d.cfg.ErrorCodes) == 0 {
		return ""
	}
	return reflect.TypeFor[C]().Name()
}

func (d *docRegistry[C]) tsErrorCodeType() string {
	if name := d.errorCodeTypeName(); name != "" {
		return name
	}
	return "string"
}

func (d *docRegistry[C]) tsUnknownErrorCode(value string) string {
	return fmt.Sprintf("%q", value)
}

func (d *docRegistry[C]) kotlinErrorCodeType() string {
	if name := d.errorCodeTypeName(); name != "" {
		return name
	}
	return "String"
}

func (d *docRegistry[C]) kotlinUnknownErrorCode(value string) string {
	if name := d.errorCodeTypeName(); name != "" {
		return fmt.Sprintf("%s.Other(%q)", name, value)
	}
	return fmt.Sprintf("%q", value)
}

func (d *docRegistry[C]) swiftErrorCodeType() string {
	if name := d.errorCodeTypeName(); name != "" {
		return name
	}
	return "String"
}

func (d *docRegistry[C]) swiftUnknownErrorCode(value string) string {
	if name := d.errorCodeTypeName(); name != "" {
		return fmt.Sprintf("%s.other(%q)", name, value)
	}
	return fmt.Sprintf("%q", value)
}

// discoverSSEStructs returns structs reachable from SSE route responses and
// named-event payloads in stable discovery order.
func (d *docRegistry[C]) discoverSSEStructs() ([]sdkType, error) {
	seeds := make([]reflect.Type, 0, len(d.cfg.Routes))
	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
		if !r.IsSSE {
			continue
		}
		seeds = append(seeds, r.Resp)
		for j := range r.SSEEvents {
			if r.SSEEvents[j].Resp != nil {
				seeds = append(seeds, r.SSEEvents[j].Resp)
			}
		}
	}
	order, err := walkSDKTypes(d.cfg, seeds)
	if err != nil {
		return nil, err
	}
	order = slices.DeleteFunc(order, func(t reflect.Type) bool { return t.Kind() != reflect.Struct })
	for _, t := range seeds {
		if special := lookupSpecial(d.cfg, t); special != nil && special.TSSource != "" && !slices.Contains(order, t) {
			if special.TSValidate == "" {
				return nil, fmt.Errorf("SSE type %s requires TSValidate", t)
			}
			order = append(order, t)
		}
	}
	result := make([]sdkType, len(order))
	for i, t := range order {
		result[i] = sdkType{Type: t}
	}
	return result, nil
}

// discoverKotlinStructs walks the API struct types reachable from route
// types and returns them in stable discovery order.
func (d *docRegistry[C]) discoverKotlinStructs() ([]sdkType, error) {
	seeds := sdkSeedTypes(d.cfg)
	order, err := walkSDKTypes(d.cfg, seeds)
	if err != nil {
		return nil, err
	}
	order = slices.DeleteFunc(order, func(t reflect.Type) bool { return t.Kind() != reflect.Struct })
	result := make([]sdkType, len(order))
	for i, t := range order {
		result[i] = sdkType{Type: t, comment: d.cfg.SectionComments[t.Name()]}
	}
	return result, nil
}

func (d *docRegistry[C]) writeKotlinClient(outDir string, out *preparedOutput) error {
	var b strings.Builder
	errorModel := clientErrorModel(d.cfg)

	// Static header and imports.
	b.WriteString("// Code generated by gen-api-sdk. DO NOT EDIT.\n")
	fmt.Fprintf(&b, "package %s\n\n", d.cfg.KotlinPackage)
	if hasTypedQueries(d.cfg) {
		b.WriteString("import kotlinx.serialization.json.encodeToJsonElement\n")
	}
	b.WriteString(`import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.channels.awaitClose
import kotlinx.coroutines.channels.trySendBlocking
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.callbackFlow
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.flow.onEach
import kotlinx.coroutines.launch
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.serialization.encodeToString
import kotlinx.serialization.serializer
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.builtins.MapSerializer
import kotlinx.serialization.builtins.nullable
import kotlinx.serialization.json.Json
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.sse.EventSource
import okhttp3.sse.EventSourceListener
import okhttp3.sse.EventSources
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException

class ApiException(
    val statusCode: Int,
`)
	fmt.Fprintf(&b, "    val code: %s,\n", d.kotlinErrorCodeType())
	b.WriteString(`    message: String,
    val details: Map<String, kotlinx.serialization.json.JsonElement>? = null,
    // The response's raw Retry-After header: delay seconds or an HTTP date.
    val retryAfter: String? = null,
) : Exception(message)

class ApiClient(
    baseURL: String,
    private val tokenProvider: (() -> String?)? = null,
    private val httpClient: OkHttpClient = OkHttpClient(),
    // Optional UTF-8 limit for named SSE lines and accumulated event data; null accepts any event size.
    private val maxSSEEventBytes: Long? = null,
) {
    init { require(maxSSEEventBytes == null || maxSSEEventBytes >= 0) }
    private val baseURL: String = baseURL.trimEnd('/')
    private val json = Json { ignoreUnknownKeys = true }
    private val jsonMediaType = "application/json".toMediaType()
    private val secureRandom = java.security.SecureRandom()
`)
	if hasTypedQueries(d.cfg) {
		b.WriteString(`
    private inline fun <reified T> queryPath(path: String, query: T, names: Map<String, String>): String {
        val values = json.encodeToJsonElement(query) as kotlinx.serialization.json.JsonObject
        val search = names.mapNotNull { (name, field) ->
            val value = values[field]
            if (value == null || value == kotlinx.serialization.json.JsonNull) null
            else java.net.URLEncoder.encode(name, "UTF-8") + "=" + java.net.URLEncoder.encode((value as kotlinx.serialization.json.JsonPrimitive).content, "UTF-8")
        }.joinToString("&")
        return path + if (search.isEmpty()) "" else "?$search"
    }
`)
	}

	b.WriteString(`
    /** 16 random bytes in unpadded base64url: 22 characters. */
    private fun randomID(): String = java.util.Base64.getUrlEncoder().withoutPadding().encodeToString(ByteArray(16).also { secureRandom.nextBytes(it) })

    private suspend inline fun <reified T> request(method: String, path: String, body: String? = null, headers: Map<String, String> = emptyMap(), crossinline decode: (String) -> T = { json.decodeFromString<T>(it) }): T {
        val url = "$baseURL$path"
        val needsBody = method in listOf("POST", "PUT", "PATCH")
        val requestBody = body?.toRequestBody(jsonMediaType)
            ?: if (needsBody) "".toRequestBody(jsonMediaType) else null
        val request = Request.Builder()
            .url(url)
            .method(method, requestBody)
            .header("Content-Type", "application/json")
            .apply {
                header("X-Request-ID", randomID())
                if (method != "GET" && method != "HEAD") header("Idempotency-Key", "\"${randomID()}\"")
                headers.forEach { (name, value) -> header(name, value) }
                tokenProvider?.invoke()?.let { header("Authorization", "Bearer $it") }
            }
            .build()
        return suspendCancellableCoroutine { cont ->
            val call = httpClient.newCall(request)
            cont.invokeOnCancellation { call.cancel() }
            call.enqueue(object : okhttp3.Callback {
                override fun onFailure(call: okhttp3.Call, e: java.io.IOException) {
                    cont.resumeWithException(e)
                }
                override fun onResponse(call: okhttp3.Call, response: Response) {
                    // Finish body processing and response cleanup before settling the continuation.
                    val result = try {
                        response.use { resp ->
                            val responseBody = resp.body?.string() ?: ""
                            if (!resp.isSuccessful) {
                                val failure = try {
`)
	fmt.Fprintf(&b, "                                    val err = json.decodeFromString<%s>(responseBody)\n", errorModel.TypeName)
	fmt.Fprintf(&b, "                                    ApiException(resp.code, %s, %s, %s, resp.header(\"Retry-After\"))\n", errorModel.KTCodeExpr, errorModel.KTMessageExpr, errorModel.KTDetailsExpr)
	b.WriteString(`                                } catch (_: Exception) {
`)
	fmt.Fprintf(&b, "                                    ApiException(resp.code, %s, responseBody, retryAfter = resp.header(\"Retry-After\"))\n", d.kotlinUnknownErrorCode("UNKNOWN"))
	b.WriteString(`                                }
                                throw failure
                            }
                            decode(responseBody)
                        }
                    } catch (e: Exception) {
                        cont.resumeWithException(e)
                        return
                    }
                    cont.resume(result)
                }
            })
        }
    }

`)

	// Generate JSON endpoint methods from routes.
	b.WriteString("    // JSON endpoints\n")
	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
		if r.IsSSE {
			continue
		}
		w, err := newRouteQueryWriter(d, r, &b, extractPathParams(r.Path))
		if err != nil {
			return err
		}
		w.writeKotlinJSONFunc()
	}
	b.WriteString("\n")

	// Generate SSE endpoint methods from routes.
	b.WriteString("    // SSE endpoints\n")
	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
		if !r.IsSSE {
			continue
		}
		w, err := newRouteQueryWriter(d, r, &b, extractPathParams(r.Path))
		if err != nil {
			return err
		}
		w.writeKotlinSSEFunc()
	}
	b.WriteString("\n")

	// sseFlow helper and reconnecting wrappers.
	b.WriteString(`    private inline fun <reified T> sseFlow(path: String): Flow<T> = stream(path) { json.decodeFromString<T>(it) }

    /** Opens a cold event stream, decoding each data frame with the supplied function. */
    fun <T> stream(path: String, method: String = "GET", body: String? = null, headers: Map<String, String> = emptyMap(), decode: (String) -> T): Flow<T> = callbackFlow {
        val requestBody = body?.toRequestBody(jsonMediaType)
            ?: if (method in listOf("PATCH", "POST", "PROPPATCH", "PUT", "REPORT")) "".toRequestBody(null) else null
        val request = Request.Builder()
            .url("$baseURL$path")
            .header("Accept", "text/event-stream")
            .apply {
                if (body != null) header("Content-Type", "application/json")
                headers.forEach { (name, value) -> header(name, value) }
                tokenProvider?.invoke()?.let { header("Authorization", "Bearer $it") }
            }
            .method(method, requestBody)
            .build()
        val factory = EventSources.createFactory(httpClient)
        val source = factory.newEventSource(request, object : EventSourceListener() {
            override fun onEvent(eventSource: EventSource, id: String?, type: String?, data: String) {
                try {
                    val event = decode(data)
                    // OkHttp invokes this on an IO callback thread; suspend reads until delivery.
                    trySendBlocking(event).getOrThrow()
                } catch (e: Exception) {
                    close(e)
                }
            }
            override fun onFailure(eventSource: EventSource, t: Throwable?, response: Response?) {
                val failure = if (t is java.io.IOException && (response == null || response.isSuccessful)) {
                    SSETransportFailure(t)
                } else {
                    t ?: response?.let { sseHTTPFailure(it) } ?: java.io.IOException("SSE connection failed")
                }
                close(failure)
            }
            override fun onClosed(eventSource: EventSource) {
                close()
            }
        })
        awaitClose { source.cancel() }
    }

    private class SSETransportFailure(cause: java.io.IOException) : java.io.IOException(cause)

    private fun sseHTTPFailure(response: Response) = ApiException(
        response.code,
`)
	fmt.Fprintf(&b, "        %s,\n", d.kotlinUnknownErrorCode("HTTP_ERROR"))
	b.WriteString(`        "SSE connection failed: HTTP ${response.code}",
        retryAfter = response.header("Retry-After"),
    )

    private inline fun <T> sseIO(read: () -> T): T = try {
        read()
    } catch (e: java.io.IOException) {
        throw SSETransportFailure(e)
    }

    private data class SSEFrame(val type: String, val id: String?, val data: String?)

    // Owns byte delimiters and frame accumulation; EOF discards any unfinished frame.
    private class SSEFrameParser(private val maxBytes: Long?) {
        private val lineBytes = okio.Buffer()
        private val data = StringBuilder()
        private var dataSize = 0L
        private var eventType = "message"
        private var eventID: String? = null
        private var previousCR = false
        private var firstLine = true

        fun accept(byte: Int): SSEFrame? {
            if (byte == 10 && previousCR) { previousCR = false; return null }
            previousCR = byte == 13
            if (byte != 10 && byte != 13) {
                if (maxBytes != null && lineBytes.size >= maxBytes) throw java.io.IOException("SSE line too large")
                lineBytes.writeByte(byte)
                return null
            }
            var line = lineBytes.readUtf8()
            if (firstLine) { line = line.removePrefix("\uFEFF"); firstLine = false }
            if (line.isEmpty()) {
                val frame = SSEFrame(eventType, eventID, if (data.isEmpty()) null else data.substring(0, data.length - 1))
                eventType = "message"
                eventID = null
                data.setLength(0)
                dataSize = 0
                return frame
            }
            if (line.startsWith(":")) return null
            val field = line.substringBefore(":")
            val value = line.substringAfter(":", "").removePrefix(" ")
            when (field) {
                "event" -> eventType = value.ifEmpty { "message" }
                "id" -> if (!value.contains('\u0000')) eventID = value
                "data" -> {
                    if (maxBytes != null) {
                        dataSize += value.toByteArray(Charsets.UTF_8).size + if (data.isEmpty()) 0 else 1
                        if (dataSize > maxBytes) throw java.io.IOException("SSE frame too large")
                    }
                    data.append(value).append('\n')
                }
            }
            return null
        }
    }

    // Named streams own framing because EventSource normalizes empty IDs to null.
    // Decode and callback failures terminate collection; unknown event types are ignored.
    // One frame is materialized at a time; flow backpressure bounds queued events, not event size.
    private fun <T> namedSSEFlow(
        path: String,
        lastEventID: String?,
        onEventID: ((String) -> Unit)?,
        decode: (String, String) -> T?,
    ): Flow<T> = callbackFlow {
        val request = Request.Builder().url("$baseURL$path")
            .header("Accept", "text/event-stream")
            .apply {
                if (lastEventID != null) header("Last-Event-ID", lastEventID)
                tokenProvider?.invoke()?.let { header("Authorization", "Bearer $it") }
            }.build()
        val call = httpClient.newCall(request)
        val reader = launch(Dispatchers.IO) {
            try {
                sseIO { call.execute() }.use { response ->
                    if (!response.isSuccessful) throw sseHTTPFailure(response)
                    val source = response.body?.source() ?: throw java.io.IOException("Missing SSE body")
                    val parser = SSEFrameParser(maxSSEEventBytes)
                    while (!sseIO { source.exhausted() }) {
                        val frame = parser.accept(sseIO { source.readByte() }.toInt() and 255) ?: continue
                        // A completed-frame ID is transport position, saved before callbacks/decode/delivery; it is not an acknowledgement.
                        frame.id?.let { onEventID?.invoke(it) }
                        frame.data?.let { data ->
                            val event = decode(frame.type, data)
                            if (event != null) send(event)
                        }
                    }
                }
                close()
            } catch (e: CancellationException) {
                // A callback can cancel only this child; terminate its output too.
                close(e)
                throw e
            } catch (e: Exception) {
                close(e)
            }
        }
        awaitClose { call.cancel(); reader.cancel() }
    }

    // Reconnecting SSE wrappers with exponential backoff.
`)

	// Generate reconnecting wrappers for SSE routes.
	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
		if !r.IsSSE {
			continue
		}
		w := &routeWriter{r: r, b: &b, params: extractPathParams(r.Path)}
		w.writeKotlinReconnectingFunc()
	}
	b.WriteString("\n")

	//nolint:dupword // Generated Kotlin identifiers are not prose.
	b.WriteString(`    // Each collection owns its backoff. Receiving primary values resets it.
    private class SSEBackoff {
        private var delayMs = 500L
        fun reset() { delayMs = 500L }
        fun nextDelay(): Long {
            val current = delayMs
            delayMs = (delayMs * 3 / 2).coerceAtMost(30_000L)
            return current
        }
    }

    // Clean EOF and failures marked at transport boundaries retry; all other failures terminate.
    private fun <T> reconnectingFlow(connect: () -> Flow<T>): Flow<T> = flow {
        val backoff = SSEBackoff()
        while (true) {
            try {
                connect().onEach { backoff.reset() }.collect { emit(it) }
            } catch (_: SSETransportFailure) {
                // Decoder, callback, HTTP, size and cancellation errors retain their identity.
            }
            delay(jitteredDelay(backoff.nextDelay()))
        }
    }

    private fun jitteredDelay(base: Long): Long = (base * (0.75 + Math.random() * 0.5)).toLong()
}
`)

	return out.write(filepath.Join(outDir, "ApiClient.kt"), b.String())
}

// discoverSwiftStructs walks the API struct types reachable from route types
// and returns them in stable discovery order, annotated with Swift section comments.
func (d *docRegistry[C]) discoverSwiftStructs() ([]sdkType, error) {
	seeds := sdkSeedTypes(d.cfg)
	order, err := walkSDKTypes(d.cfg, seeds)
	if err != nil {
		return nil, err
	}
	order = slices.DeleteFunc(order, func(t reflect.Type) bool { return t.Kind() != reflect.Struct })
	result := make([]sdkType, len(order))
	for i, t := range order {
		result[i] = sdkType{Type: t, comment: d.cfg.SectionComments[t.Name()]}
	}
	return result, nil
}

func (d *docRegistry[C]) writeSwiftClient(outDir string, out *preparedOutput) error {
	var b strings.Builder
	errorModel := clientErrorModel(d.cfg)

	b.WriteString("// Code generated by gen-api-sdk. DO NOT EDIT.\n")
	if hasTypedQueries(d.cfg) {
		b.WriteString("import CoreFoundation\n")
	}
	//nolint:dupword // Generated Swift identifiers are not prose.
	b.WriteString(`import Foundation

private struct SSETransportFailure: Error { let underlying: Error }

// Cancellation can race with URLSession returning its data task.
private final class SSETaskOwner {
    private enum State {
        case waiting
        case installed(URLSessionDataTask)
        case cancelled
    }
    private let lock = NSLock()
    private var state = State.waiting
    func install(_ task: URLSessionDataTask) {
        lock.lock()
        switch state {
        case .waiting:
            state = .installed(task)
            lock.unlock()
        case .cancelled:
            lock.unlock()
            task.cancel()
        case .installed:
            lock.unlock()
            preconditionFailure("SSE response task already installed")
        }
    }
    func cancel() {
        lock.lock()
        let task: URLSessionDataTask?
        if case .installed(let installed) = state { task = installed } else { task = nil }
        state = .cancelled
        lock.unlock()
        // Cancellation may invoke callbacks; never perform it while holding the lock.
        task?.cancel()
    }
    deinit { cancel() }
}

private struct SSEFrame {
    let type: String
    let id: String?
    let data: Data?
}

// Owns delimiters across pulls and frame accumulation; EOF discards unfinished frames.
private struct SSEFrameParser {
    let maxBytes: Int?
    private var eventType = "message"
    private var eventID: String?
    private var dataLines: [String] = []
    private var dataSize = 0
    private var lineBytes: [UInt8] = []
    private var previousCR = false
    private var firstLine = true

    init(maxBytes: Int?) { self.maxBytes = maxBytes }

    mutating func accept(_ byte: UInt8) throws -> SSEFrame? {
        if byte == 10 && previousCR { previousCR = false; return nil }
        previousCR = byte == 13
        if byte != 10 && byte != 13 {
            if let limit = maxBytes, lineBytes.count >= limit { throw URLError(.dataLengthExceedsMaximum) }
            lineBytes.append(byte)
            return nil
        }
        var line = String(decoding: lineBytes, as: UTF8.self)
        lineBytes.removeAll(keepingCapacity: true)
        if firstLine {
            if line.hasPrefix("\u{FEFF}") { line.removeFirst() }
            firstLine = false
        }
        if line.isEmpty {
            let frame = SSEFrame(type: eventType, id: eventID,
                data: dataLines.isEmpty ? nil : Data(dataLines.joined(separator: "\n").utf8))
            eventType = "message"
            eventID = nil
            dataLines.removeAll(keepingCapacity: true)
            dataSize = 0
            return frame
        }
        if line.hasPrefix(":") { return nil }
        let parts = line.split(separator: ":", maxSplits: 1, omittingEmptySubsequences: false)
        let field = parts[0]
        var value = parts.count > 1 ? String(parts[1]) : ""
        if value.hasPrefix(" ") { value.removeFirst() }
        switch field {
        case "event": eventType = value.isEmpty ? "message" : value
        case "id": if !value.contains("\0") { eventID = value }
        case "data":
            if let limit = maxBytes {
                dataSize += value.utf8.count + (dataLines.isEmpty ? 0 : 1)
                if dataSize > limit { throw URLError(.dataLengthExceedsMaximum) }
            }
            dataLines.append(value)
        default: break
        }
        return nil
    }
}

// Pull one message at a time: no producer task or decoded-event queue.
// Memory is proportional to one materialized event; only an explicit size limit rejects large events.
private final class SSEFrameReader<T> {
    private enum State {
        case unopened
        case reading(URLSession.AsyncBytes.Iterator)
        case finished
    }
    private let open: () async throws -> URLSession.AsyncBytes
    private let decode: (String, Data) throws -> T?
    private let onEventID: ((String) -> Void)?
    private var parser: SSEFrameParser
    private let owner = SSETaskOwner()
    private var state = State.unopened
    init(open: @escaping () async throws -> URLSession.AsyncBytes,
         onEventID: ((String) -> Void)?, maxSSEEventBytes: Int?, decode: @escaping (String, Data) throws -> T?) {
        self.open = open
        self.onEventID = onEventID
        self.parser = SSEFrameParser(maxBytes: maxSSEEventBytes)
        self.decode = decode
    }
    deinit { owner.cancel() }
    func next() async throws -> T? {
        let owner = self.owner
        return try await withTaskCancellationHandler {
            do { return try await self.readNext() }
            catch { self.state = .finished; owner.cancel(); throw error }
        } onCancel: { owner.cancel() }
    }
    private func readNext() async throws -> T? {
        try _Concurrency.Task.checkCancellation()
        var iterator: URLSession.AsyncBytes.Iterator
        switch state {
        case .unopened:
            let bytes = try await open()
            owner.install(bytes.task)
            iterator = bytes.makeAsyncIterator()
            state = .reading(iterator)
        case .reading(let current):
            iterator = current
        case .finished:
            return nil
        }
        while true {
            try _Concurrency.Task.checkCancellation()
            let nextByte: UInt8?
            do { nextByte = try await iterator.next() }
            catch {
                try _Concurrency.Task.checkCancellation()
                throw SSETransportFailure(underlying: error)
            }
            guard let byte = nextByte else {
                state = .finished
                owner.cancel()
                return nil
            }
            guard let frame = try parser.accept(byte) else { continue }
            // A completed-frame ID is transport position, saved before callbacks/decode/delivery; it is not an acknowledgement.
            if let id = frame.id { onEventID?(id) }
            if let data = frame.data, let event = try decode(frame.type, data) {
                state = .reading(iterator)
                return event
            }
        }
    }
}

// Receiving primary values resets the platform's fixed-delay backoff.
private struct SSEBackoff {
    private var delayNs: UInt64 = 500_000_000
    mutating func reset() { delayNs = 500_000_000 }
    mutating func nextDelay() -> UInt64 {
        let current = delayNs
        delayNs = min(delayNs * 3 / 2, 4_000_000_000)
        return current
    }
}

private final class SSEReconnectReader<T> {
    private enum State {
        case connecting
        case reading(AsyncThrowingStream<T, Error>.Iterator)
        case finished
    }
    private let connect: () -> AsyncThrowingStream<T, Error>
    private var state = State.connecting
    private var backoff = SSEBackoff()
    init(_ connect: @escaping () -> AsyncThrowingStream<T, Error>) { self.connect = connect }
    func next() async throws -> T? {
        do {
            while true {
                try _Concurrency.Task.checkCancellation()
                var iterator: AsyncThrowingStream<T, Error>.Iterator
                switch state {
                case .connecting:
                    iterator = connect().makeAsyncIterator()
                    state = .reading(iterator)
                case .reading(let current):
                    iterator = current
                case .finished:
                    return nil
                }
                do {
                    if let value = try await iterator.next() {
                        state = .reading(iterator)
                        backoff.reset()
                        return value
                    }
                } catch is SSETransportFailure {
                    // Only failures marked at network boundaries are retryable.
                }
                // Clean EOF also retries, after waiting; cursor storage belongs to the returned stream.
                state = .connecting
                try await _Concurrency.Task.sleep(nanoseconds: backoff.nextDelay())
            }
        } catch {
            state = .finished
            throw error
        }
    }
}

private enum SSEDecodeFailure {
    case discard
    case terminate
}

private final class SSECursor {
    private let lock = NSLock()
    private var value: String?
    init(_ value: String?) { self.value = value }
    func get() -> String? {
        lock.lock()
        defer { lock.unlock() }
        return value
    }
    func set(_ value: String) {
        lock.lock()
        defer { lock.unlock() }
        self.value = value
    }
}

public struct ApiError: Error {
    public let statusCode: Int
`)
	fmt.Fprintf(&b, "    public let code: %s\n", d.swiftErrorCodeType())
	b.WriteString(`    public let message: String
    public let details: [String: JSONValue]?
    /// The response's raw Retry-After header: delay seconds or an HTTP date.
    public let retryAfter: String?
}

public final class ApiClient {
    private let baseURL: String
    private let tokenProvider: (() -> String?)?
    private let urlSession: URLSession
    private let encoder = JSONEncoder()
    private let decoder = JSONDecoder()
    private let maxSSEEventBytes: Int?

    // maxSSEEventBytes optionally bounds named SSE lines and accumulated UTF-8 data; nil accepts any event size.
    public init(baseURL: String, tokenProvider: (() -> String?)? = nil, maxSSEEventBytes: Int? = nil) {
        if let maxSSEEventBytes { precondition(maxSSEEventBytes >= 0) }
        self.maxSSEEventBytes = maxSSEEventBytes
        self.baseURL = baseURL.hasSuffix("/") ? String(baseURL.dropLast()) : baseURL
        self.tokenProvider = tokenProvider
        self.urlSession = URLSession(configuration: .default)
    }

    // 16 random bytes in unpadded base64url: 22 characters. The system generator is cryptographically secure.
    private static func randomID() -> String {
        let bytes = (0..<16).map { _ in UInt8.random(in: .min ... .max) }
        return Data(bytes).base64EncodedString().replacingOccurrences(of: "+", with: "-").replacingOccurrences(of: "/", with: "_").replacingOccurrences(of: "=", with: "")
    }

    private func request<T: Decodable>(_ method: String, path: String, body: Data? = nil, headers: [String: String] = [:]) async throws -> T {
        var req = URLRequest(url: URL(string: baseURL + path)!)
        req.httpMethod = method
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.setValue(Self.randomID(), forHTTPHeaderField: "X-Request-ID")
        if method != "GET" && method != "HEAD" {
            req.setValue("\"\(Self.randomID())\"", forHTTPHeaderField: "Idempotency-Key")
        }
        for (name, value) in headers {
            req.setValue(value, forHTTPHeaderField: name)
        }
        req.timeoutInterval = 60
        if let token = tokenProvider?() {
            req.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        if let body {
            req.httpBody = body
        } else if ["POST", "PUT", "PATCH"].contains(method) {
            req.httpBody = Data()
        }
        let (data, response) = try await urlSession.data(for: req)
        let httpResponse = response as! HTTPURLResponse
        guard (200..<300).contains(httpResponse.statusCode) else {
`)
	fmt.Fprintf(&b, "            if let errResp = try? decoder.decode(%s.self, from: data) {\n", errorModel.TypeName)
	fmt.Fprintf(&b, "                throw ApiError(statusCode: httpResponse.statusCode, code: %s,\n                               message: %s, details: %s,\n                               retryAfter: httpResponse.value(forHTTPHeaderField: \"Retry-After\"))\n", errorModel.SwiftCodeExpr, errorModel.SwiftMessageExpr, errorModel.SwiftDetailsExpr)
	b.WriteString(`            }
`)
	fmt.Fprintf(&b, "            throw ApiError(statusCode: httpResponse.statusCode, code: %s,\n", d.swiftUnknownErrorCode("UNKNOWN"))
	b.WriteString(`                           message: String(data: data, encoding: .utf8) ?? "", details: nil,
                           retryAfter: httpResponse.value(forHTTPHeaderField: "Retry-After"))
        }
        return try decoder.decode(T.self, from: data)
    }

    private func namedSSEStream<T>(
        path: String, lastEventID: String?, onEventID: ((String) -> Void)?,
        decode: @escaping (String, Data) throws -> T?
    ) -> AsyncThrowingStream<T, Error> {
        // Decode and callback failures terminate iteration; unknown event types are ignored.
        let reader = SSEFrameReader(open: {
            var req = URLRequest(url: URL(string: self.baseURL + path)!)
            req.setValue("text/event-stream", forHTTPHeaderField: "Accept")
            if let lastEventID { req.setValue(lastEventID, forHTTPHeaderField: "Last-Event-ID") }
            if let token = self.tokenProvider?() { req.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization") }
            let bytes: URLSession.AsyncBytes
            let response: URLResponse
            do { (bytes, response) = try await self.urlSession.bytes(for: req) }
            catch {
                try _Concurrency.Task.checkCancellation()
                throw SSETransportFailure(underlying: error)
            }
            if let response = response as? HTTPURLResponse, !(200..<300).contains(response.statusCode) {
                bytes.task.cancel()
                throw URLError(.badServerResponse)
            }
            return bytes
        }, onEventID: onEventID, maxSSEEventBytes: maxSSEEventBytes, decode: decode)
        return AsyncThrowingStream(unfolding: { try await reader.next() })
    }

    // One-shot plain streams discard decode failures; reconnecting streams terminate on them.
    // Framing and pull-based delivery are shared with named streams.
    private func sseStream<T: Decodable>(path: String, decodeFailure: SSEDecodeFailure) -> AsyncThrowingStream<T, Error> {
        let reader = SSEFrameReader<T>(open: {
            var req = URLRequest(url: URL(string: self.baseURL + path)!)
            req.setValue("text/event-stream", forHTTPHeaderField: "Accept")
            if let token = self.tokenProvider?() {
                req.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
            }
            let bytes: URLSession.AsyncBytes
            let response: URLResponse
            do { (bytes, response) = try await self.urlSession.bytes(for: req) }
            catch {
                try _Concurrency.Task.checkCancellation()
                throw SSETransportFailure(underlying: error)
            }
            if let httpResponse = response as? HTTPURLResponse,
               !(200..<300).contains(httpResponse.statusCode) {
                bytes.task.cancel()
                throw ApiError(
`)
	fmt.Fprintf(&b, "                    statusCode: httpResponse.statusCode, code: %s,\n", d.swiftUnknownErrorCode("HTTP_ERROR"))
	b.WriteString(`                    message: "SSE connection failed with status \(httpResponse.statusCode)", details: nil,
                    retryAfter: httpResponse.value(forHTTPHeaderField: "Retry-After"))
            }
            return bytes
        }, onEventID: nil, maxSSEEventBytes: nil, decode: { _, data in
            switch decodeFailure {
            case .discard: return try? self.decoder.decode(T.self, from: data)
            case .terminate: return try self.decoder.decode(T.self, from: data)
            }
        })
        return AsyncThrowingStream(unfolding: { try await reader.next() })
    }

    private func reconnectingStream<T>(_ connect: @escaping () -> AsyncThrowingStream<T, Error>) -> AsyncThrowingStream<T, Error> {
        let reader = SSEReconnectReader(connect)
        return AsyncThrowingStream(unfolding: { try await reader.next() })
    }

`)

	if hasTypedQueries(d.cfg) {
		b.WriteString(`
    private func queryPath<T: Swift.Encodable>(_ path: String, _ query: T, _ names: [(String, String)]) throws -> String {
        let values = try Foundation.JSONSerialization.jsonObject(with: encoder.encode(query)) as! [String: Any]
        let allowed = Foundation.CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~")
        let search = names.compactMap { name, field -> String? in
            guard let value = values[field], !(value is Foundation.NSNull) else { return nil }
            let text: String
            if let number = value as? Foundation.NSNumber {
                text = CoreFoundation.CFGetTypeID(number) == CoreFoundation.CFBooleanGetTypeID() ? (number.boolValue ? "true" : "false") : number.stringValue
            } else { text = value as! String }
            return (name.addingPercentEncoding(withAllowedCharacters: allowed) ?? "") + "=" + (text.addingPercentEncoding(withAllowedCharacters: allowed) ?? "")
        }.joined(separator: "&")
        return path + (search.isEmpty ? "" : "?" + search)
    }
`)
	}

	// JSON endpoint methods.
	b.WriteString("    // JSON endpoints\n")
	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
		if r.IsSSE {
			continue
		}
		w, err := newRouteQueryWriter(d, r, &b, extractPathParams(r.Path))
		if err != nil {
			return err
		}
		w.writeSwiftJSONFunc()
	}
	b.WriteString("\n")

	// SSE endpoint methods.
	b.WriteString("    // SSE endpoints\n")
	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
		if !r.IsSSE {
			continue
		}
		w, err := newRouteQueryWriter(d, r, &b, extractPathParams(r.Path))
		if err != nil {
			return err
		}
		w.writeSwiftSSEFunc()
	}
	b.WriteString("\n")

	// Reconnecting SSE wrappers.
	b.WriteString("    // Reconnecting SSE wrappers with exponential backoff\n")
	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
		if !r.IsSSE {
			continue
		}
		w, err := newRouteQueryWriter(d, r, &b, extractPathParams(r.Path))
		if err != nil {
			return err
		}
		w.writeSwiftReconnectingFunc()
	}
	b.WriteString("}\n")

	return out.write(filepath.Join(outDir, "ApiClient.swift"), b.String())
}

// discoverTSStructs walks route types and ErrorResponse, and annotates
// each struct with its source file for section grouping.
func (d *docRegistry[C]) discoverTSStructs() ([]sdkType, error) {
	seeds := sdkSeedTypes(d.cfg)
	order, err := walkSDKTypes(d.cfg, seeds)
	if err != nil {
		return nil, err
	}
	order = slices.DeleteFunc(order, func(t reflect.Type) bool { return t.Kind() != reflect.Struct })
	result := make([]sdkType, len(order))
	for i, t := range order {
		result[i] = sdkType{Type: t, comment: d.typeFile[t.Name()]}
	}
	return result, nil
}

// jsonByteSlice follows encoding/json's base64 slice special case.
func jsonByteSlice(t reflect.Type) bool {
	if t.Kind() != reflect.Slice || t.Elem().Kind() != reflect.Uint8 {
		return false
	}
	p := reflect.PointerTo(t.Elem())
	return !p.Implements(reflect.TypeFor[json.Marshaler]()) && !p.Implements(reflect.TypeFor[encoding.TextMarshaler]())
}

// jsonOmittable matches encoding/json's field omission rules. A struct with
// omitempty is never empty; omitzero uses the zero value or IsZero method.
func jsonOmittable(t reflect.Type, opts []string) bool {
	if slices.Contains(opts, "omitzero") {
		return true
	}
	if !slices.Contains(opts, "omitempty") {
		return false
	}
	switch t.Kind() {
	case reflect.Array:
		return t.Len() == 0
	case reflect.Map, reflect.Slice, reflect.String, reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Interface, reflect.Pointer:
		return true
	default:
		return false
	}
}

// jsonNilable reports whether the Go value can encode as JSON null.
func jsonNilable(t reflect.Type) bool {
	// Only these kinds can have a nil JSON representation.
	//nolint:exhaustive // All other reflect kinds are non-nilable.
	switch t.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		return true
	}
	return false
}

// jsonThreeState reports fields that can be omitted, present as null, or
// present as another value. Custom marshalers and IsZero methods may retain
// null even when the field's own zero value is usually omitted.
func jsonThreeState[C ~string](cfg *apispec.Config[C], t reflect.Type, opts []string) bool {
	if !jsonOmittable(t, opts) {
		return false
	}
	if t.Kind() == reflect.Interface {
		return true
	}
	if t.Kind() == reflect.Pointer && jsonNilable(t.Elem()) {
		return true
	}
	if (t.Kind() == reflect.Map || t.Kind() == reflect.Slice) && slices.Contains(opts, "omitzero") && !slices.Contains(opts, "omitempty") {
		z := reflect.TypeFor[interface{ IsZero() bool }]()
		if t.Implements(z) || reflect.PointerTo(t).Implements(z) {
			return true
		}
	}
	base := t
	for base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	if special := lookupSpecial(cfg, base); special != nil &&
		(t.Implements(reflect.TypeFor[json.Marshaler]()) || base.Implements(reflect.TypeFor[json.Marshaler]()) || reflect.PointerTo(base).Implements(reflect.TypeFor[json.Marshaler]())) {
		// A mapping that admits arbitrary JSON can explicitly encode null even
		// when the enclosing Go pointer is non-nil.
		return strings.Contains(special.TSType, "null") || strings.HasPrefix(special.TSType, "any") || strings.HasPrefix(special.TSType, "unknown") || special.SwiftType == "JSONValue" || special.KTType == "JsonElement"
	}
	return false
}

// goTypeToTS maps a Go reflect.Type to its TypeScript type string.
func (d *docRegistry[C]) goTypeToTS(t reflect.Type) (string, error) {
	return d.goTypeToTSValue(t, true)
}

// goTypeToTSValue maps nilable values to a null union unless a containing
// field's omission rule suppresses that value before encoding.
func (d *docRegistry[C]) goTypeToTSValue(t reflect.Type, nullable bool) (string, error) {
	if t.Kind() == reflect.Pointer {
		inner, err := d.goTypeToTSValue(t.Elem(), true)
		if err != nil {
			return "", err
		}
		if nullable && !strings.HasSuffix(inner, " | null") {
			inner += " | null"
		}
		return inner, nil
	}
	if nullable && (t.Kind() == reflect.Slice || t.Kind() == reflect.Map) {
		inner, err := d.goTypeToTSValue(t, false)
		if err != nil {
			return "", err
		}
		return inner + " | null", nil
	}

	if m := lookupSpecial(d.cfg, t); m != nil {
		return m.TSType, nil
	}
	if jsonByteSlice(t) {
		return "string", nil
	}
	switch t {
	case reflect.TypeFor[map[string]bool]():
		return "{ [key: string]: boolean}", nil
	case reflect.TypeFor[map[string]string]():
		return "{ [key: string]: string}", nil
	}

	if _, ok := d.aliasNames[t.Name()]; ok {
		return t.Name(), nil
	}

	switch t.Kind() {
	case reflect.String:
		return "string", nil
	case reflect.Int:
		return "number /* int */", nil
	case reflect.Int32:
		return "number /* int32 */", nil
	case reflect.Int64:
		return "number /* int64 */", nil
	case reflect.Uint64:
		return "number /* uint64 */", nil
	case reflect.Float64:
		return "number /* float64 */", nil
	case reflect.Bool:
		return "boolean", nil
	case reflect.Slice:
		if isSDKPkg(d.cfg, t.PkgPath()) {
			return t.Name(), nil // Named slice.
		}
		e, err := d.goTypeToTS(t.Elem())
		if err != nil {
			return "", err
		}
		if strings.Contains(e, " | ") {
			e = "(" + e + ")"
		}
		return e + "[]", nil
	case reflect.Map:
		if isSDKPkg(d.cfg, t.PkgPath()) {
			return t.Name(), nil
		}
		k, err := d.goTypeToTS(t.Key())
		if err != nil {
			return "", err
		}
		v, err := d.goTypeToTS(t.Elem())
		if err != nil {
			return "", err
		}
		return "{ [key: " + k + "]: " + v + "}", nil
	case reflect.Struct:
		return t.Name(), nil
	default:
		return "", fmt.Errorf("goTypeToTS: unhandled kind %s for %s", t.Kind(), t)
	}
}

// emitTSStruct writes a TypeScript interface to b.
func (d *docRegistry[C]) emitTSStruct(b *strings.Builder, t reflect.Type) error {
	if doc := d.typeDoc[t.Name()]; doc != "" {
		b.WriteString(formatBlockDoc(doc, ""))
	}
	name := t.Name()
	fmt.Fprintf(b, "export interface %s {\n", name)
	fields, err := jsonFields(d.cfg, t)
	if err != nil {
		return err
	}
	for _, f := range fields {
		sf := f.field
		jsonName, opts := parseJSONTag(sf.Tag.Get("json"))
		if jsonName == "" {
			jsonName = sf.Name
		}
		optional := jsonOmittable(sf.Type, opts)
		tsType, err := d.goTypeToTSValue(sf.Type, !optional || jsonThreeState(d.cfg, sf.Type, opts))
		if err != nil {
			return fmt.Errorf("%s.%s: %w", name, jsonName, err)
		}

		fdoc := ""
		if fdocs, ok := d.fieldDoc[f.owner.Name()]; ok {
			fdoc = fdocs[sf.Name]
		}
		b.WriteString(formatBlockDoc(fdoc, "  "))

		key := tsObjectKey(jsonName)
		if optional {
			fmt.Fprintf(b, "  %s?: %s;\n", key, tsType)
		} else {
			fmt.Fprintf(b, "  %s: %s;\n", key, tsType)
		}
	}
	b.WriteString("}\n")
	return nil
}

// generateTSTypes generates TypeScript DTO definitions from the Go DTO structs.
func (d *docRegistry[C]) generateTSTypes(outDir string, out *preparedOutput) error {
	var b strings.Builder
	b.WriteString("// Code generated by gen-api-sdk. DO NOT EDIT.\n")
	for _, special := range d.cfg.SpecialTypes {
		if special.TSSource != "" {
			fmt.Fprintf(&b, "import type { %s } from \"./custom.%s.gen\";\nexport type { %s } from \"./custom.%s.gen\";\n", special.TSType, special.Type.Name(), special.TSType, special.Type.Name())
		}
	}
	b.WriteString("/** ISO 8601 timestamp string (e.g. \"2026-04-13T12:00:00Z\"). */\n")
	b.WriteString("export type ISOTimestamp = string & { readonly __brand: \"ISOTimestamp\" };\n")

	allStructs, err := d.discoverTSStructs()
	if err != nil {
		return err
	}

	for _, a := range d.aliases {
		b.WriteString("\n")
		a.writeTS(&b, a.name == d.errorCodeTypeName())
	}

	// Named container declarations in graph order.
	namedSlices, err := collectNamedContainers(d.cfg)
	if err != nil {
		return err
	}
	for _, ns := range namedSlices {
		name := ns.Name()
		b.WriteString("\n")
		if doc := d.typeDoc[name]; doc != "" {
			b.WriteString(formatBlockDoc(doc, ""))
		}
		if jsonByteSlice(ns) {
			fmt.Fprintf(&b, "export type %s = string;\n", name)
			continue
		}
		elemType, err := d.goTypeToTS(ns.Elem())
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if ns.Kind() == reflect.Map {
			key, err := d.goTypeToTS(ns.Key())
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "export type %s = { [key: %s]: %s };\n", name, key, elemType)
		} else {
			if strings.Contains(elemType, " | ") {
				elemType = "(" + elemType + ")"
			}
			fmt.Fprintf(&b, "export type %s = %s[];\n", name, elemType)
		}
	}

	// Emit structs in discovery order.
	for _, ks := range allStructs {
		name := ks.Type.Name()
		b.WriteString("\n")
		if err := d.emitTSStruct(&b, ks.Type); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}

	return out.write(filepath.Join(outDir, "types.gen.ts"), b.String())
}

// tsFieldValidator validates JSON values, preserving null for nilable types.
func (d *docRegistry[C]) tsFieldValidator(t reflect.Type, pathExpr, pathLit string) (string, error) {
	return d.tsFieldValueValidator(t, pathExpr, pathLit, true)
}

func (d *docRegistry[C]) tsFieldValueValidator(t reflect.Type, pathExpr, pathLit string, nullable bool) (string, error) {
	return d.tsFieldValueValidatorSeen(t, pathExpr, pathLit, nullable, map[reflect.Type]struct{}{})
}

func (d *docRegistry[C]) tsFieldValueValidatorSeen(t reflect.Type, pathExpr, pathLit string, nullable bool, active map[reflect.Type]struct{}) (string, error) {
	if t.Kind() == reflect.Pointer {
		inner, err := d.tsFieldValueValidatorSeen(t.Elem(), pathExpr, pathLit, true, active)
		if err != nil {
			return "", err
		}
		if nullable {
			return fmt.Sprintf("(%s === null ? null : %s)", pathExpr, inner), nil
		}
		return inner, nil
	}
	if nullable && (t.Kind() == reflect.Slice || t.Kind() == reflect.Map) {
		inner, err := d.tsFieldValueValidatorSeen(t, pathExpr, pathLit, false, active)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("(%s === null ? null : %s)", pathExpr, inner), nil
	}
	if m := lookupSpecial(d.cfg, t); m != nil {
		if m.TSValidate != "" {
			return fmt.Sprintf(m.TSValidate, pathExpr, pathLit), nil
		}
		if m.TSSource != "" {
			return "", fmt.Errorf("SSE type %s requires TSValidate", t)
		}
	}
	if jsonByteSlice(t) {
		return fmt.Sprintf("asString(%s, %q)", pathExpr, pathLit), nil
	}
	if t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
		if _, ok := active[t]; ok {
			return "", fmt.Errorf("recursive SSE container %s is unsupported", t)
		}
		active[t] = struct{}{}
		defer delete(active, t)
		inner, err := d.tsFieldValueValidatorSeen(t.Elem(), "v", pathLit+"[element]", true, active)
		if err != nil {
			return "", err
		}
		fn := "(v) => " + inner
		if t.Kind() == reflect.Slice {
			return fmt.Sprintf("validateArray(%s, %q, %s)", pathExpr, pathLit, fn), nil
		}
		return fmt.Sprintf("validateRecord(%s, %q, %s)", pathExpr, pathLit, fn), nil
	}
	if t.Kind() == reflect.Struct && isSDKPkg(d.cfg, t.PkgPath()) {
		return fmt.Sprintf("validate%s(%s)", t.Name(), pathExpr), nil
	}
	expr, err := tsPrimitiveValidator(d.cfg, t, pathExpr, pathLit)
	if err != nil {
		return "", err
	}
	if _, ok := d.aliasNames[t.Name()]; ok {
		return fmt.Sprintf("(%s as %s)", expr, t.Name()), nil
	}
	return expr, nil
}

// emitTSDiscriminator writes a discriminated union validator with a kind-based
// dispatch. When kind has known enum values, optional fields whose JSON names
// match those values are required variant payloads; other fields are common
// metadata. Without enum values, all optional fields are treated as variants.
func (d *docRegistry[C]) emitTSDiscriminator(b *strings.Builder, t reflect.Type) error {
	name := t.Name()
	fmt.Fprintf(b, "export function validate%s(raw: ValidatorInput): %s {\n", name, name)
	fmt.Fprintf(b, "  const obj = asObject(raw, %q);\n", name)

	// Read discriminator values from the same enum metadata emitted in the SDK.
	var kindExpr string
	var kinds []string
	fields, err := jsonFields(d.cfg, t)
	if err != nil {
		return err
	}
	for _, f := range fields {
		sf := f.field
		jsonName, _ := parseJSONTag(sf.Tag.Get("json"))
		if jsonName == "kind" || (jsonName == "" && sf.Name == "Kind") {
			expr := "asString(obj[\"kind\"], \"" + name + ".kind\")"
			if _, ok := d.aliasNames[sf.Type.Name()]; ok {
				expr = "(" + expr + " as " + sf.Type.Name() + ")"
			}
			kindExpr = expr
			for _, a := range d.aliases {
				if a.name == sf.Type.Name() {
					for _, c := range a.constants {
						kinds = append(kinds, c.value)
					}
					break
				}
			}
			break
		}
	}
	if kindExpr == "" {
		kindExpr = "asString(obj[\"kind\"], \"" + name + ".kind\")"
	}
	b.WriteString("  if (!Object.prototype.hasOwnProperty.call(obj, \"kind\")) throw new TypeError(\"missing required field: kind\");\n")
	baseFields := []tsFieldBinding{{jsonName: "kind", expr: kindExpr}}
	var variantFields []tsFieldBinding

	for _, f := range fields {
		sf := f.field
		jsonName, opts := parseJSONTag(sf.Tag.Get("json"))
		if jsonName == "" {
			jsonName = sf.Name
		}
		if jsonName == "kind" {
			continue
		}
		omit := jsonOmittable(sf.Type, opts)
		pathExpr := fmt.Sprintf("obj[%q]", jsonName)
		pathLit := fmt.Sprintf("%s.%s", name, jsonName)

		expr, err := d.tsFieldValidator(sf.Type, pathExpr, pathLit)
		if err != nil {
			return fmt.Errorf("%s.%s: %w", name, jsonName, err)
		}
		if !omit || (len(kinds) != 0 && !slices.Contains(kinds, jsonName)) {
			if !omit {
				fmt.Fprintf(b, "  if (!Object.prototype.hasOwnProperty.call(obj, %q)) throw new TypeError(%q);\n", jsonName, "missing required field: "+pathLit)
			}
			// Common metadata keeps its declared optionality.
			if omit {
				expr, err = d.tsFieldValueValidator(sf.Type, pathExpr, pathLit, jsonThreeState(d.cfg, sf.Type, opts))
				if err != nil {
					return fmt.Errorf("%s.%s: %w", name, jsonName, err)
				}
			}
			baseFields = append(baseFields, tsFieldBinding{jsonName: jsonName, expr: expr, optional: omit})
		} else {
			expr, err = d.tsFieldValueValidator(sf.Type, pathExpr, pathLit, jsonThreeState(d.cfg, sf.Type, opts))
			if err != nil {
				return fmt.Errorf("%s.%s: %w", name, jsonName, err)
			}
			// Variant field: extracted in the switch.
			variantFields = append(variantFields, tsFieldBinding{jsonName: jsonName, expr: expr})
		}
	}

	b.WriteString("  const result: " + name + " = {\n")
	for _, bf := range baseFields {
		if bf.optional {
			fmt.Fprintf(b, "    ...(Object.prototype.hasOwnProperty.call(obj, %q) ? { %s: %s } : {}),\n", bf.jsonName, tsObjectKey(bf.jsonName), bf.expr)
		} else {
			fmt.Fprintf(b, "    %s: %s,\n", tsObjectKey(bf.jsonName), bf.expr)
		}
	}
	b.WriteString("  };\n")
	b.WriteString("  switch (result.kind) {\n")
	for _, vf := range variantFields {
		fmt.Fprintf(b, "    case %q:\n", vf.jsonName)
		fmt.Fprintf(b, "      if (!Object.prototype.hasOwnProperty.call(obj, %q)) throw new TypeError(%q);\n", vf.jsonName, "missing required field: "+name+"."+vf.jsonName)
		fmt.Fprintf(b, "      Object.defineProperty(result, %q, { value: %s, enumerable: true, writable: true, configurable: true });\n", vf.jsonName, vf.expr)
		b.WriteString("      break;\n")
	}
	b.WriteString("    // Unknown kinds pass through.\n")
	b.WriteString("  }\n")
	b.WriteString("  return result;\n")
	b.WriteString("}\n")
	return nil
}

// emitTSValidator writes a validateXxx(raw: ValidatorInput): Xxx function for a struct.
func (d *docRegistry[C]) emitTSValidator(b *strings.Builder, t reflect.Type) error {
	name := t.Name()
	fmt.Fprintf(b, "export function validate%s(raw: ValidatorInput): %s {\n", name, name)
	if special := lookupSpecial(d.cfg, t); special != nil && special.TSSource != "" {
		if special.TSValidate == "" {
			return fmt.Errorf("SSE type %s requires TSValidate", t)
		}
		fmt.Fprintf(b, "  return %s;\n}\n", fmt.Sprintf(special.TSValidate, "raw", name))
		return nil
	}
	fmt.Fprintf(b, "  const obj = asObject(raw, %q);\n", name)
	var entries strings.Builder
	var required strings.Builder

	fields, err := jsonFields(d.cfg, t)
	if err != nil {
		return err
	}
	for _, f := range fields {
		sf := f.field
		jsonName, opts := parseJSONTag(sf.Tag.Get("json"))
		if jsonName == "" {
			jsonName = sf.Name
		}
		optional := jsonOmittable(sf.Type, opts)

		if !optional {
			fmt.Fprintf(&required, "  if (!Object.prototype.hasOwnProperty.call(obj, %q)) throw new TypeError(%q);\n", jsonName, "missing required field: "+name+"."+jsonName)
		}
		pathExpr := fmt.Sprintf("obj[%q]", jsonName)
		pathLit := fmt.Sprintf("%s.%s", name, jsonName)
		var expr string
		var err error
		if optional {
			expr, err = d.tsFieldValueValidator(sf.Type, pathExpr, pathLit, jsonThreeState(d.cfg, sf.Type, opts))
		} else {
			expr, err = d.tsFieldValidator(sf.Type, pathExpr, pathLit)
		}
		if err != nil {
			return fmt.Errorf("%s.%s: %w", name, jsonName, err)
		}
		if optional {
			fmt.Fprintf(&entries, "    ...(Object.prototype.hasOwnProperty.call(obj, %q) ? { %s: %s } : {}),\n", jsonName, tsObjectKey(jsonName), expr)
		} else {
			fmt.Fprintf(&entries, "    %s: %s,\n", tsObjectKey(jsonName), expr)
		}
	}

	b.WriteString(required.String())
	b.WriteString("  return {\n")
	b.WriteString(entries.String())
	b.WriteString("  };\n")
	b.WriteString("}\n")
	return nil
}

// generateTSValidate generates TypeScript runtime validators for SSE DTO structs.
func (d *docRegistry[C]) generateTSValidate(outDir string, out *preparedOutput) error {
	// Collect all types referenced by validators. ISOTimestamp is the only
	// type not discoverable from Go struct reflection (it's a TypeScript alias
	// for time.Time).
	needed, err := d.discoverSSEStructs()
	if err != nil {
		return err
	}
	if len(needed) == 0 {
		if hasSSERoutes(d.cfg) {
			return errors.New("SSE routes configured without reachable SSE DTO validators")
		}
		return nil
	}

	var b strings.Builder
	b.WriteString("// Code generated by gen-api-sdk. DO NOT EDIT.\n\n")
	b.WriteString("// Runtime schema validators for SSE payloads.\n")
	b.WriteString("// Each validator checks structural correctness at runtime and throws\n")
	b.WriteString("// TypeError on mismatch. Unknown kinds pass through for forward compat.\n\n")

	refTypes := map[string]struct{}{}
	seenTypes := map[reflect.Type]struct{}{}
	var collectAliases func(reflect.Type)
	collectAliases = func(t reflect.Type) {
		if _, ok := seenTypes[t]; ok {
			return
		}
		seenTypes[t] = struct{}{}
		if _, ok := d.aliasNames[t.Name()]; ok {
			refTypes[t.Name()] = struct{}{}
		}
		if lookupSpecial(d.cfg, t) != nil {
			return
		}
		switch t.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
			collectAliases(t.Elem())
		default:
		}
	}
	for _, ks := range needed {
		refTypes[ks.Type.Name()] = struct{}{}
		if special := lookupSpecial(d.cfg, ks.Type); special != nil && special.TSSource != "" {
			collectAliases(ks.Type)
			continue
		}
		// Collect alias types used by struct fields (for union type casts).
		fields, err := jsonFields(d.cfg, ks.Type)
		if err != nil {
			return err
		}
		for _, field := range fields {
			collectAliases(field.field.Type)
		}
	}
	refTypes["ISOTimestamp"] = struct{}{}
	for _, special := range d.cfg.SpecialTypes {
		if _, needed := seenTypes[special.Type]; needed && special.TSValidator != "" {
			fmt.Fprintf(&b, "import { %s } from \"./custom.%s.gen\";\n", special.TSValidator, special.Type.Name())
		}
	}

	if len(refTypes) > 0 {
		sorted := slices.Sorted(maps.Keys(refTypes))
		b.WriteString("import type { ")
		for i, name := range sorted {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(name)
		}
		b.WriteString(" } from \"./types.gen\";\n\n")
	}

	// Helper functions.
	b.WriteString("// ---- helpers ----\n\n")
	b.WriteString("type ValidatorInput = unknown;\n")
	b.WriteString("type ObjectValue = Record<string, ValidatorInput>;\n")
	b.WriteString("type ValueValidator<T> = (v: ValidatorInput) => T;\n\n")
	b.WriteString("function asObject(v: ValidatorInput, path: string): ObjectValue {\n")
	b.WriteString("  if (typeof v !== \"object\" || v === null || Array.isArray(v)) {\n")
	b.WriteString("    throw new TypeError(path + \": expected object\");\n")
	b.WriteString("  }\n")
	b.WriteString("  return v as ObjectValue;\n")
	b.WriteString("}\n\n")
	b.WriteString("function asString(v: ValidatorInput, path: string): string {\n")
	b.WriteString("  if (typeof v !== \"string\") {\n")
	b.WriteString("    throw new TypeError(path + \": expected string, got \" + typeof v);\n")
	b.WriteString("  }\n")
	b.WriteString("  return v;\n")
	b.WriteString("}\n\n")
	b.WriteString("function asNumber(v: ValidatorInput, path: string): number {\n")
	b.WriteString("  if (typeof v !== \"number\" || Number.isNaN(v)) {\n")
	b.WriteString("    throw new TypeError(path + \": expected number, got \" + typeof v);\n")
	b.WriteString("  }\n")
	b.WriteString("  return v;\n")
	b.WriteString("}\n\n")
	b.WriteString("function asBoolean(v: ValidatorInput, path: string): boolean {\n")
	b.WriteString("  if (typeof v !== \"boolean\") {\n")
	b.WriteString("    throw new TypeError(path + \": expected boolean, got \" + typeof v);\n")
	b.WriteString("  }\n")
	b.WriteString("  return v;\n")
	b.WriteString("}\n\n")
	b.WriteString("function validateArray<T>(v: ValidatorInput, path: string, elemValidator: ValueValidator<T>): T[] {\n")
	b.WriteString("  if (!Array.isArray(v)) {\n")
	b.WriteString("    throw new TypeError(path + \": expected array, got \" + (v === null ? \"null\" : typeof v));\n")
	b.WriteString("  }\n")
	b.WriteString("  return v.map((e) => elemValidator(e));\n")
	b.WriteString("}\n\n")
	b.WriteString("function validateRecord<T>(v: ValidatorInput, path: string, valValidator: ValueValidator<T>): Record<string, T> {\n")
	b.WriteString("  if (typeof v !== \"object\" || v === null || Array.isArray(v)) {\n")
	b.WriteString("    throw new TypeError(path + \": expected object, got \" + (v === null ? \"null\" : Array.isArray(v) ? \"array\" : typeof v));\n")
	b.WriteString("  }\n")
	b.WriteString("  const result: Record<string, T> = {};\n")
	b.WriteString("  for (const k of Object.keys(v as ObjectValue)) {\n")
	b.WriteString("    Object.defineProperty(result, k, { value: valValidator((v as ObjectValue)[k]), enumerable: true, writable: true, configurable: true });\n")
	b.WriteString("  }\n")
	b.WriteString("  return result;\n")
	b.WriteString("}\n")

	// Generate validators for SSE-relevant structs: EventMessage sub-types,
	// TaskListEvent's referenced types, and UsageResp's referenced types.
	discriminated := map[string]struct{}{}
	for _, n := range d.cfg.Discriminated {
		discriminated[n] = struct{}{}
	}

	for _, ks := range needed {
		name := ks.Type.Name()
		b.WriteString("\n")
		_, isDiscriminated := discriminated[name]
		special := lookupSpecial(d.cfg, ks.Type)
		if isDiscriminated && (special == nil || special.TSSource == "") {
			if err := d.emitTSDiscriminator(&b, ks.Type); err != nil {
				return fmt.Errorf("validate%s: %w", name, err)
			}
			continue
		}
		if err := d.emitTSValidator(&b, ks.Type); err != nil {
			return fmt.Errorf("validate%s: %w", name, err)
		}
	}

	return out.write(filepath.Join(outDir, "validate.gen.ts"), b.String())
}

// generateTS generates the TypeScript API client as a createApiClient factory.
//
// TODO: api.gen.ts may import a type that types.gen.ts lacks. With routes and
// no ErrorModel, clientErrorModel defaults TypeName to "ErrorResponse", and
// the import below names it whether or not a Go type of that name is seeded;
// sdkTypeValidator.validate adds it to its import set the same way. This is a
// hypothesis from reading the code, not observed output. Confirm by generating
// a version with routes, no ErrorModel, and no ErrorResponse type, then
// compiling its TypeScript. If confirmed, reject that configuration in
// sdkTypeValidator.validate, or seed the error model type.
func (d *docRegistry[C]) generateTS(outDir string, out *preparedOutput) error {
	errorModel := clientErrorModel(d.cfg)
	hasRequest := len(d.cfg.Routes) > 0
	// Collect all referenced types for the import statement.
	types := map[string]struct{}{}
	validators := map[string]struct{}{}
	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
		if n := routeReqName(r); n != "" {
			types[n] = struct{}{}
		}
		if r.Query != nil {
			types[r.Query.Name()] = struct{}{}
		}
		types[routeRespName(r)] = struct{}{}
		if r.IsSSE {
			validators["validate"+routeRespName(r)] = struct{}{}
			for j := range r.SSEEvents {
				e := &r.SSEEvents[j]
				if e.Resp != nil {
					types[e.Resp.Name()] = struct{}{}
					validators["validate"+e.Resp.Name()] = struct{}{}
				}
			}
		}
	}
	if hasRequest {
		types[errorModel.TypeName] = struct{}{}
	}
	if name := d.errorCodeTypeName(); name != "" {
		types[name] = struct{}{}
	}

	sorted := slices.Sorted(maps.Keys(types))

	var b strings.Builder
	b.WriteString("// Code generated by gen-api-sdk. DO NOT EDIT.\n")
	if len(sorted) > 0 {
		fmt.Fprintf(&b, "import type { %s } from \"./types.gen\";\n", strings.Join(sorted, ", "))
	}
	if len(validators) > 0 {
		sortedVal := slices.Sorted(maps.Keys(validators))
		fmt.Fprintf(&b, "import { %s } from \"./validate.gen\";\n", strings.Join(sortedVal, ", "))
	}
	b.WriteString("\n")

	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
		w := &routeWriter{r: r, b: &b, params: extractPathParams(r.Path)}
		w.writeTSSSEHandlers()
	}

	// APIError class.
	b.WriteString(`export class APIError extends Error {
  constructor(
    public status: number,
`)
	fmt.Fprintf(&b, "    public code: %s,\n", d.tsErrorCodeType())
	b.WriteString(`    public details?: Record<string, unknown>,
    /** The response's raw Retry-After header: delay seconds or an HTTP date. */
    public retryAfter: string | null = null,
  ) {
    super(code);
  }
}

`)

	b.WriteString("export type FetchFn = (url: string, init?: RequestInit) => Promise<Response>;\n\n")
	if hasRequest {
		// getRandomValues, unlike randomUUID, also works outside secure contexts.
		b.WriteString(`/** 16 random bytes in unpadded base64url: 22 characters. */
function randomID(): string {
  return btoa(String.fromCharCode(...crypto.getRandomValues(new Uint8Array(16)))).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

`)
		b.WriteString(`function makeRequester(fetchFn: FetchFn) {
  return async function request<T>(method: string, path: string, body: unknown, headers: Record<string, string> | undefined, callerSignal?: AbortSignal): Promise<T> {
    const deadline = AbortSignal.timeout(60_000);
    const signal = callerSignal ? AbortSignal.any([callerSignal, deadline]) : deadline;
    signal.throwIfAborted();
    // A new X-Request-ID for each call and, on a write, a new Idempotency-Key, which a retry
    // resending this request keeps, so the server can recognize a repeated write.
    const ids: Record<string, string> = { "X-Request-ID": randomID() };
    if (method !== "GET" && method !== "HEAD") ids["Idempotency-Key"] = ` + "`\"${randomID()}\"`" + `;
    const init: RequestInit = { method, headers: { "Content-Type": "application/json", ...ids, ...headers }, signal };
    if (body !== undefined) init.body = JSON.stringify(body);
    const res = await fetchFn(path, init);
    if (!res.ok) {
      // A body that is not the error model, such as a proxy's plain-text 429, keeps its status.
      const retryAfter = res.headers.get("Retry-After");
      const text = await res.text();
      let e: APIError;
      try {
`)
		fmt.Fprintf(&b, "        const err = JSON.parse(text) as %s;\n", errorModel.TypeName)
		fmt.Fprintf(&b, "        e = new APIError(res.status, %s, %s, retryAfter);\n", errorModel.TSCodeExpr, errorModel.TSDetailsExpr)
		fmt.Fprintf(&b, "        e.message = %s;\n", errorModel.TSMessageExpr)
		b.WriteString(`      } catch {
`)
		fmt.Fprintf(&b, "        e = new APIError(res.status, %s, undefined, retryAfter);\n", d.tsUnknownErrorCode("UNKNOWN"))
		b.WriteString(`        e.message = text;
      }
      throw e;
    }
    return res.json() as Promise<T>;
  };
}

`)
	}

	// createApiClient factory function wrapping all methods.
	b.WriteString("// createApiClient returns an API client bound to the given fetch function.\n")
	b.WriteString("// When fetchFn is omitted, globalThis.fetch is used.\n")
	b.WriteString("// eslint-disable-next-line @typescript-eslint/no-explicit-any\n")
	if hasRequest {
		b.WriteString("export function createApiClient(fetchFn: FetchFn = (globalThis as any).fetch.bind(globalThis)) {\n")
		b.WriteString("  const request = makeRequester(fetchFn);\n")
	} else {
		b.WriteString("export function createApiClient(_fetchFn: FetchFn = (globalThis as any).fetch.bind(globalThis)) {\n")
	}

	b.WriteString("  return {\n")

	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
		if routeClientScope(d.cfg.ClientScopes, r.Path) != nil {
			continue
		}
		w, err := newRouteQueryWriter(d, r, &b, extractPathParams(r.Path))
		if err != nil {
			return err
		}
		if r.IsSSE {
			w.writeTSSSEMethod()
		} else {
			w.writeTSJSONMethod()
		}
	}
	for j := range d.cfg.ClientScopes {
		scope := &d.cfg.ClientScopes[j]
		fmt.Fprintf(&b, "    %s: (%s: string) => ({\n", scope.Name, scope.Parameter)
		for i := range d.cfg.Routes {
			r := &d.cfg.Routes[i]
			if routeClientScope(d.cfg.ClientScopes, r.Path) != scope {
				continue
			}
			w, err := newRouteQueryWriter(d, r, &b, slices.DeleteFunc(extractPathParams(r.Path), func(p string) bool { return p == scope.Parameter }))
			if err != nil {
				return err
			}
			if r.IsSSE {
				w.writeTSSSEMethod()
			} else {
				w.writeTSJSONMethod()
			}
		}
		b.WriteString("    }),\n")
	}

	b.WriteString("  };\n")
	b.WriteString("}\n\nexport type APIClient = ReturnType<typeof createApiClient>;\n")

	return out.write(filepath.Join(outDir, "api.gen.ts"), b.String())
}

func routeClientScope(scopes []apispec.ClientScope, path string) *apispec.ClientScope {
	for i := range scopes {
		if path == scopes[i].PathPrefix || strings.HasPrefix(path, scopes[i].PathPrefix+"/") {
			return &scopes[i]
		}
	}
	return nil
}

// generateKotlin generates Types.kt and ApiClient.kt in outDir.
func (d *docRegistry[C]) generateKotlin(outDir string, out *preparedOutput) error {
	if err := d.writeKotlinTypes(outDir, out); err != nil {
		return err
	}
	return d.writeKotlinClient(outDir, out)
}

func (d *docRegistry[C]) goTypeToKotlin(t reflect.Type) (string, error) {
	return d.goTypeToKotlinValue(t, false)
}

func (d *docRegistry[C]) goTypeToKotlinValue(t reflect.Type, nullable bool) (string, error) {
	if t.Kind() == reflect.Pointer {
		inner, err := d.goTypeToKotlinValue(t.Elem(), true)
		if err != nil {
			return "", err
		}
		if nullable && !strings.HasSuffix(inner, "?") {
			inner += "?"
		}
		return inner, nil
	}
	if nullable && (t.Kind() == reflect.Map || t.Kind() == reflect.Slice) {
		inner, err := d.goTypeToKotlinValue(t, false)
		if err != nil {
			return "", err
		}
		return inner + "?", nil
	}

	// Special cases.
	if m := lookupSpecial(d.cfg, t); m != nil {
		return m.KTType, nil
	}
	if jsonByteSlice(t) {
		return "ByteArray", nil
	}

	// Named string aliases (Harness, EventKind).
	if _, ok := d.aliasNames[t.Name()]; ok {
		return t.Name(), nil
	}

	switch t.Kind() {
	case reflect.String:
		return "String", nil
	case reflect.Int:
		return "Int", nil
	case reflect.Int32:
		return "Int", nil
	case reflect.Int64:
		return "Long", nil
	case reflect.Uint64:
		return "Long", nil // JSON numbers; unsigned semantics not enforced at wire level.
	case reflect.Float64:
		return "Double", nil
	case reflect.Bool:
		return "Boolean", nil
	case reflect.Slice:
		if isSDKPkg(d.cfg, t.PkgPath()) {
			return t.Name(), nil // Named slice.
		}
		e, err := d.goTypeToKotlinValue(t.Elem(), true)
		if err != nil {
			return "", err
		}
		return "List<" + e + ">", nil
	case reflect.Map:
		if isSDKPkg(d.cfg, t.PkgPath()) {
			return t.Name(), nil
		}
		k, err := d.goTypeToKotlin(t.Key())
		if err != nil {
			return "", err
		}
		v, err := d.goTypeToKotlinValue(t.Elem(), true)
		if err != nil {
			return "", err
		}
		return "Map<" + k + ", " + v + ">", nil
	case reflect.Struct:
		return t.Name(), nil
	default:
		return "", fmt.Errorf("goTypeToKotlin: unhandled kind %s for %s", t.Kind(), t)
	}
}

// parseStructFields extracts kotlinField entries from a reflect.Type.
func (d *docRegistry[C]) parseStructFields(t reflect.Type) (kotlinFields, error) {
	selected, err := jsonFields(d.cfg, t)
	if err != nil {
		return nil, err
	}
	fields := make(kotlinFields, 0, len(selected))
	names := make(map[string]struct{}, len(selected))
	for _, f := range selected {
		sf := f.field
		jsonName, opts := parseJSONTag(sf.Tag.Get("json"))
		if jsonName == "" {
			jsonName = sf.Name
		}
		omit := jsonOmittable(sf.Type, opts)

		ft := sf.Type
		ktType, err := d.goTypeToKotlin(ft)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", t.Name(), jsonName, err)
		}
		nullable := omit || jsonNilable(ft)
		if base, ok := strings.CutSuffix(ktType, "?"); ok {
			ktType = base
			nullable = true
		}

		ktName := kotlinPropertyName(sf.Name, jsonName)
		if !isIdentifier(ktName) {
			return nil, fmt.Errorf("invalid generated Kotlin property name %q for %s.%s", ktName, t, sf.Name)
		}
		if _, ok := names[ktName]; ok {
			return nil, fmt.Errorf("duplicate generated Kotlin property name %q in %s", ktName, t)
		}
		names[ktName] = struct{}{}
		sn := ""
		if ktName != jsonName || needsSerialName(jsonName) {
			sn = jsonName
		}

		doc := ""
		if fdocs, ok := d.fieldDoc[f.owner.Name()]; ok {
			doc = fdocs[sf.Name]
		}

		fields = append(fields, kotlinField{
			jsonName:   jsonName,
			ktName:     ktName,
			ktType:     ktType,
			nullable:   nullable,
			optional:   omit,
			presence:   jsonThreeState(d.cfg, ft, opts),
			serialName: sn,
			doc:        doc,
		})
	}
	return fields, nil
}

// emitKotlinStruct writes a @Serializable Kotlin DTO class to b.
func (d *docRegistry[C]) emitKotlinStruct(b *strings.Builder, t reflect.Type) error {
	return d.emitKotlinStructVariant(b, t, false)
}

func (d *docRegistry[C]) emitKotlinStructVariant(b *strings.Builder, t reflect.Type, query bool) error {
	if doc := d.typeDoc[t.Name()]; doc != "" {
		b.WriteString(formatBlockDoc(doc, ""))
	}
	fields, err := d.parseStructFields(t)
	if err != nil {
		return err
	}
	name := t.Name()
	if query {
		name += "Query"
		selected, err := jsonFields(d.cfg, t)
		if err != nil {
			return err
		}
		for i := range fields {
			_, opts := parseJSONTag(selected[i].field.Tag.Get("json"))
			if selected[i].field.Type.Kind() == reflect.Pointer || slices.Contains(opts, "omitempty") || slices.Contains(opts, "omitzero") {
				fields[i].nullable, fields[i].optional, fields[i].presence = true, true, false
			}
		}
	}

	if len(fields) == 0 {
		b.WriteString("@Serializable\n")
		fmt.Fprintf(b, "class %s\n", name)
		return nil
	}

	// Compact single-line form for structs with ≤2 fields and no field metadata.
	if len(fields) <= 2 && !fields.needBlock() {
		b.WriteString("@Serializable\n")
		fmt.Fprintf(b, "data class %s(", name)
		for i := range fields {
			if i > 0 {
				b.WriteString(", ")
			}
			fields[i].writeDecl(b)
		}
		b.WriteString(")\n")
		return nil
	}

	b.WriteString("@Serializable\n")
	fmt.Fprintf(b, "data class %s(\n", name)
	for i := range fields {
		f := &fields[i]
		if f.doc != "" {
			b.WriteString(formatBlockDoc(f.doc, "    "))
		}
		b.WriteString("    ")
		if f.serialName != "" {
			fmt.Fprintf(b, "@SerialName(%s) ", kotlinStringLiteral(f.serialName))
		}
		f.writeDecl(b)
		b.WriteString(",\n")
	}
	b.WriteString(")\n")
	return nil
}

func (d *docRegistry[C]) writeKotlinTypes(outDir string, out *preparedOutput) error {
	var b strings.Builder
	b.WriteString("// Code generated by gen-api-sdk. DO NOT EDIT.\n")
	b.WriteString("@file:UseSerializers(InstantSerializer::class, ByteStringSerializer::class)\n@file:OptIn(kotlinx.serialization.ExperimentalSerializationApi::class)\n\n")
	fmt.Fprintf(&b, "package %s\n\n", d.cfg.KotlinPackage)
	b.WriteString("import java.time.Instant\n")
	b.WriteString("import kotlinx.serialization.KSerializer\n")
	b.WriteString("import kotlinx.serialization.SerialName\n")
	b.WriteString("import kotlinx.serialization.Serializable\n")
	b.WriteString("import kotlinx.serialization.UseSerializers\n")
	b.WriteString("import kotlinx.serialization.descriptors.PrimitiveKind\n")
	b.WriteString("import kotlinx.serialization.descriptors.PrimitiveSerialDescriptor\n")
	b.WriteString("import kotlinx.serialization.encoding.Decoder\n")
	b.WriteString("import kotlinx.serialization.encoding.Encoder\n")
	b.WriteString("import kotlinx.serialization.json.JsonElement\n\n")
	b.WriteString("import kotlinx.serialization.descriptors.nullable\n")
	b.WriteString(`
/** A JSON field that may be omitted, null, or a value. */
@kotlinx.serialization.Serializable(with = JSONPresenceSerializer::class)
sealed interface JSONPresence<out T> {
    data object Missing : JSONPresence<Nothing>
    data object Null : JSONPresence<Nothing>
    data class Value<T>(val value: T) : JSONPresence<T>
}

@OptIn(kotlinx.serialization.ExperimentalSerializationApi::class)
class JSONPresenceSerializer<T>(private val valueSerializer: KSerializer<T>) : KSerializer<JSONPresence<T>> {
    override val descriptor = valueSerializer.descriptor.nullable
    override fun serialize(encoder: Encoder, value: JSONPresence<T>) {
        when (value) {
            JSONPresence.Missing -> error("A missing field must be omitted")
            JSONPresence.Null -> encoder.encodeNull()
            is JSONPresence.Value -> valueSerializer.serialize(encoder, value.value)
        }
    }
    override fun deserialize(decoder: Decoder): JSONPresence<T> =
        if (decoder.decodeNotNullMark()) JSONPresence.Value(valueSerializer.deserialize(decoder))
        else { decoder.decodeNull(); JSONPresence.Null }
}

`)
	b.WriteString(`/** Encodes Go byte slices using JSON base64 strings. */
object ByteStringSerializer : KSerializer<ByteArray> {
    override val descriptor = PrimitiveSerialDescriptor("GoBytes", PrimitiveKind.STRING)
    override fun serialize(encoder: Encoder, value: ByteArray) = encoder.encodeString(java.util.Base64.getEncoder().encodeToString(value))
    override fun deserialize(decoder: Decoder): ByteArray = java.util.Base64.getDecoder().decode(decoder.decodeString())
}

`)
	// InstantSerializer: converts between ISO 8601 strings and java.time.Instant.
	b.WriteString("/** Serializes [Instant] as an ISO 8601 string. */\n")
	b.WriteString("object InstantSerializer : KSerializer<Instant> {\n")
	b.WriteString("    override val descriptor = PrimitiveSerialDescriptor(\"Instant\", PrimitiveKind.STRING)\n")
	b.WriteString("    override fun serialize(encoder: Encoder, value: Instant) = encoder.encodeString(value.toString())\n")
	b.WriteString("    override fun deserialize(decoder: Decoder): Instant = Instant.parse(decoder.decodeString())\n")
	b.WriteString("}\n")

	// Sealed interfaces with serializer for exhaustive when.
	for i := range d.aliases {
		a := &d.aliases[i]
		b.WriteString("\n")
		// Sealed interface.
		fmt.Fprintf(&b, "@Serializable(with = %sSerializer::class)\n", a.name)
		fmt.Fprintf(&b, "sealed interface %s {\n", a.name)
		fmt.Fprintf(&b, "    val value: String\n")
		// Data objects for each known value.
		for _, c := range a.constants {
			fmt.Fprintf(&b, "    @Serializable\n")
			fmt.Fprintf(&b, "    data object %s : %s {\n", a.shortName(c), a.name)
			fmt.Fprintf(&b, "        override val value = %s\n", kotlinStringLiteral(c.value))
			b.WriteString("    }\n")
		}
		// Catch-all for forward compatibility.
		b.WriteString("    @Serializable\n")
		fmt.Fprintf(&b, "    data class Other(override val value: String) : %s\n", a.name)
		b.WriteString("}\n\n")
		// Serializer.
		fmt.Fprintf(&b, "object %sSerializer : KSerializer<%s> {\n", a.name, a.name)
		b.WriteString("    override val descriptor = PrimitiveSerialDescriptor(\"" + a.name + "\", PrimitiveKind.STRING)\n")
		fmt.Fprintf(&b, "    override fun serialize(encoder: Encoder, value: %s) = encoder.encodeString(value.value)\n", a.name)
		fmt.Fprintf(&b, "    override fun deserialize(decoder: Decoder): %s {\n", a.name)
		fmt.Fprintf(&b, "        val v = decoder.decodeString()\n")
		fmt.Fprintf(&b, "        return when (v) {\n")
		for _, c := range a.constants {
			fmt.Fprintf(&b, "            %s -> %s.%s\n", kotlinStringLiteral(c.value), a.name, a.shortName(c))
		}
		fmt.Fprintf(&b, "            else -> %s.Other(v)\n", a.name)
		b.WriteString("        }\n")
		b.WriteString("    }\n")
		b.WriteString("}\n")
	}
	if len(d.cfg.ErrorCodes) == 0 {
		b.WriteString("\nobject ErrorCodes {\n}\n")
	}

	// Structs: auto-discovered from route types and their transitive fields.
	kcStructs, err := d.discoverKotlinStructs()
	if err != nil {
		return err
	}

	// Named container type aliases.
	containers, err := collectNamedContainers(d.cfg)
	if err != nil {
		return err
	}
	for _, ns := range containers {
		if jsonByteSlice(ns) {
			fmt.Fprintf(&b, "\ntypealias %s = ByteArray\n", ns.Name())
			continue
		}
		ktElem, err := d.goTypeToKotlinValue(ns.Elem(), true)
		if err != nil {
			return fmt.Errorf("%s: %w", ns.Name(), err)
		}
		if ns.Kind() == reflect.Map {
			key, err := d.goTypeToKotlin(ns.Key())
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "\ntypealias %s = Map<%s, %s>\n", ns.Name(), key, ktElem)
		} else {
			fmt.Fprintf(&b, "\ntypealias %s = List<%s>\n", ns.Name(), ktElem)
		}
	}

	for _, ks := range kcStructs {
		b.WriteString("\n")
		if ks.comment != "" {
			fmt.Fprintf(&b, "// %s\n\n", ks.comment)
		}
		if err := d.emitKotlinStruct(&b, ks.Type); err != nil {
			return err
		}
	}

	queryTypes := map[reflect.Type]struct{}{}
	for _, r := range d.cfg.Routes {
		if _, seen := queryTypes[r.Query]; r.Query != nil && !seen {
			queryTypes[r.Query] = struct{}{}
			b.WriteString("\n")
			if err := d.emitKotlinStructVariant(&b, r.Query, true); err != nil {
				return err
			}
		}
	}
	return out.write(filepath.Join(outDir, "Types.kt"), b.String())
}

// generateMarkdownDoc generates an API reference from the route table.
func (d *docRegistry[C]) generateMarkdownDoc(path string, out *preparedOutput) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", d.cfg.APIDocTitle)
	b.WriteString("<!-- Code generated by gen-api-sdk; DO NOT EDIT. -->\n\n")
	if d.cfg.APIDocIntro != "" {
		b.WriteString(d.cfg.APIDocIntro)
		b.WriteString("\n\n")
	}
	b.WriteString("Type notation: `JSONValue` means any valid JSON value.\n")

	groups := docGroupRoutes(d.cfg.Routes)

	// Route tables.
	for _, g := range groups {
		fmt.Fprintf(&b, "\n## %s\n\n", g.name)
		b.WriteString("| Method | Path | Description | Request | Response |\n")
		b.WriteString("|--------|------|-------------|---------|----------|\n")
		for i := range g.routes {
			r := &g.routes[i]
			req := ""
			if r.Req != nil {
				req = "`" + strings.ReplaceAll(routeJSONType(r.Req, false, TypeScript), "|", "\\|") + "`"
			}
			if r.Query != nil {
				if req != "" {
					req += "<br>"
				}
				req += "Query: `" + r.Query.Name() + "Query`"
			}
			resp := "`" + strings.ReplaceAll(routeJSONType(r.Resp, r.IsArray, TypeScript), "|", "\\|") + "`"
			if r.IsSSE {
				resp += " SSE"
				if len(r.SSEEvents) > 0 {
					named := make([]string, 0, len(r.SSEEvents))
					for j := range r.SSEEvents {
						e := &r.SSEEvents[j]
						name := "`" + e.Name + "`"
						if e.Resp != nil {
							name += " (`" + e.Resp.Name() + "`)"
						}
						named = append(named, name)
					}
					resp += "<br>Named events: " + strings.Join(named, ", ")
				}
			}
			fmt.Fprintf(&b, "| %s | `%s` | %s | %s | %s |\n", r.Method, r.Path, markdownCell(r.Doc), req, resp)
		}
	}

	seenQueries := map[reflect.Type]struct{}{}
	for _, r := range d.cfg.Routes {
		if r.Query == nil {
			continue
		}
		if _, ok := seenQueries[r.Query]; ok {
			continue
		}
		seenQueries[r.Query] = struct{}{}
		fields, err := routeQueryFields(d.cfg, &r)
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "\n### %sQuery parameters\n\n| Parameter | Type | Required |\n|-----------|------|----------|\n", r.Query.Name())
		for _, f := range fields {
			typ, err := goTypeToDocValue(d.cfg, f.field.Type, false)
			if err != nil {
				return err
			}
			typ = strings.TrimSuffix(typ, " | null")
			required := ""
			if f.required() {
				required = "yes"
			}
			fmt.Fprintf(&b, "| `%s` | `%s` | %s |\n", f.name, strings.ReplaceAll(typ, "|", "\\|"), required)
		}
	}

	// Errors section.
	b.WriteString("\n## Errors\n\n")
	if d.cfg.ErrorDoc != "" {
		b.WriteString(d.cfg.ErrorDoc)
		b.WriteString("\n\n")
	} else {
		b.WriteString("All errors return:\n\n")
		b.WriteString("```json\n")
		b.WriteString("{\n")
		b.WriteString("  \"error\": { \"code\": \"<CODE>\", \"message\": \"...\" },\n")
		b.WriteString("  \"details\": { ... }\n")
		b.WriteString("}\n")
		b.WriteString("```\n\n")
	}
	b.WriteString("| HTTP | Code |\n")
	b.WriteString("|------|------|\n")
	for _, e := range d.cfg.ErrorCodes {
		fmt.Fprintf(&b, "| %d | `%s` |\n", e.Status, e.Code)
	}

	// Types section.
	b.WriteString("\n## Types\n")
	for i := range d.aliases {
		d.writeDocAlias(&b, &d.aliases[i])
	}
	seeds := routeSeedTypes(d.cfg)
	if d.cfg.DocumentExtraSeeds {
		seeds = sdkSeedTypes(d.cfg)
	}
	// Discover documented types in stable order, including cyclic references.
	types, err := walkSDKTypes(d.cfg, seeds)
	if err != nil {
		return err
	}
	for _, t := range types {
		if t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
			if jsonByteSlice(t) {
				fmt.Fprintf(&b, "\n### %s\n\n`type %s = base64 string`\n", t.Name(), t.Name())
				continue
			}
			elem, err := goTypeToDoc(d.cfg, t.Elem())
			if err != nil {
				return err
			}
			if strings.Contains(elem, " | ") {
				elem = "(" + elem + ")"
			}
			typ := elem + "[]"
			if t.Kind() == reflect.Map {
				key, err := goTypeToDoc(d.cfg, t.Key())
				if err != nil {
					return err
				}
				typ = "Record<" + key + ", " + elem + ">"
			}
			fmt.Fprintf(&b, "\n### %s\n\n`type %s = %s`\n", t.Name(), t.Name(), typ)
			continue
		}
		if t.Kind() != reflect.Struct {
			continue
		}
		if err := d.writeDocType(&b, t); err != nil {
			return err
		}
	}

	return out.write(path, b.String())
}

func (d *docRegistry[C]) writeDocAlias(b *strings.Builder, a *aliasInfo) {
	if len(a.constants) == 0 {
		return
	}
	fmt.Fprintf(b, "\n### %s\n\n", a.name)
	if typeDoc := d.typeDoc[a.name]; typeDoc != "" {
		fmt.Fprintf(b, "%s\n\n", typeDoc)
	}
	b.WriteString("| Value | Description |\n")
	b.WriteString("|-------|-------------|\n")
	for _, c := range a.constants {
		fmt.Fprintf(b, "| `%s` | %s |\n", c.value, markdownCell(c.doc))
	}
}

// markdownCell renders a Go doc comment as one Markdown table cell. A table
// row ends at a newline, so it joins blocks with <br><br>, list items and code
// lines with <br>, and the lines of a paragraph with spaces. It escapes pipes
// that would split the cell.
func markdownCell(doc string) string {
	var p comment.Parser
	blocks := p.Parse(doc).Content
	out := make([]string, 0, len(blocks))
	for _, blk := range blocks {
		if s := markdownCellBlock(blk); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "<br><br>")
}

func markdownCellBlock(blk comment.Block) string {
	switch blk := blk.(type) {
	case *comment.Paragraph:
		return markdownCellText(blk.Text)
	case *comment.Heading:
		return "**" + markdownCellText(blk.Text) + "**"
	case *comment.List:
		items := make([]string, 0, len(blk.Items))
		for _, it := range blk.Items {
			parts := make([]string, 0, len(it.Content))
			for _, c := range it.Content {
				parts = append(parts, markdownCellBlock(c))
			}
			marker := "•"
			if it.Number != "" {
				marker = it.Number + "."
			}
			items = append(items, marker+" "+strings.Join(parts, " "))
		}
		return strings.Join(items, "<br>")
	case *comment.Code:
		// A code span cannot hold a <br>, so each line is HTML; GFM splits cells
		// on a pipe even inside HTML.
		lines := strings.Split(strings.TrimSuffix(blk.Text, "\n"), "\n")
		for i, l := range lines {
			trimmed := strings.TrimLeft(l, " \t")
			indent := strings.ReplaceAll(l[:len(l)-len(trimmed)], "\t", "    ")
			indent = strings.Repeat("&nbsp;", len(indent))
			lines[i] = "<code>" + indent + strings.ReplaceAll(html.EscapeString(trimmed), "|", "&#124;") + "</code>"
		}
		return strings.Join(lines, "<br>")
	default:
		return ""
	}
}

// markdownCellText renders inline doc text on one line.
func markdownCellText(texts []comment.Text) string {
	var b strings.Builder
	var walk func([]comment.Text)
	walk = func(texts []comment.Text) {
		for _, t := range texts {
			switch t := t.(type) {
			case comment.Plain:
				b.WriteString(string(t))
			case comment.Italic:
				b.WriteString("*" + string(t) + "*")
			case *comment.Link:
				if t.Auto {
					b.WriteString(t.URL)
					continue
				}
				b.WriteString("[")
				walk(t.Text)
				b.WriteString("](" + t.URL + ")")
			case *comment.DocLink:
				walk(t.Text)
			}
		}
	}
	walk(texts)
	return strings.ReplaceAll(strings.Join(strings.Fields(b.String()), " "), "|", `\|`)
}

func (d *docRegistry[C]) writeDocType(b *strings.Builder, t reflect.Type) error {
	fmt.Fprintf(b, "\n### %s\n\n", t.Name())
	if typeDoc := d.typeDoc[t.Name()]; typeDoc != "" {
		fmt.Fprintf(b, "%s\n\n", typeDoc)
	}
	b.WriteString("| Field | Type | Description | Required |\n")
	b.WriteString("|-------|------|-------------|----------|\n")
	fields, err := jsonFields(d.cfg, t)
	if err != nil {
		return err
	}
	for _, f := range fields {
		sf := f.field
		jsonName, opts := parseJSONTag(sf.Tag.Get("json"))
		if jsonName == "" {
			jsonName = sf.Name
		}
		optional := jsonOmittable(sf.Type, opts)
		typeName, err := goTypeToDocValue(d.cfg, sf.Type, !optional || jsonThreeState(d.cfg, sf.Type, opts))
		if err != nil {
			return fmt.Errorf("%s.%s: %w", t.Name(), jsonName, err)
		}
		req := "yes"
		if optional {
			req = ""
		}
		fieldDoc := ""
		if fdocs, ok := d.fieldDoc[f.owner.Name()]; ok {
			fieldDoc = markdownCell(fdocs[sf.Name])
		}
		if name := sf.Tag.Get("query"); name != "" && name != "-" {
			if fieldDoc != "" {
				fieldDoc += "<br>"
			}
			fieldDoc += "Query parameter: `" + name + "`."
		}
		fmt.Fprintf(b, "| `%s` | `%s` | %s | %s |\n", jsonName, strings.ReplaceAll(typeName, "|", "\\|"), fieldDoc, req)
	}
	return nil
}

// goTypeToSwift maps a Go reflect.Type to its Swift type string.
func (d *docRegistry[C]) goTypeToSwift(t reflect.Type) (string, error) {
	return d.goTypeToSwiftValue(t, false)
}

func (d *docRegistry[C]) goTypeToSwiftValue(t reflect.Type, nullable bool) (string, error) {
	if t.Kind() == reflect.Pointer {
		inner, err := d.goTypeToSwiftValue(t.Elem(), true)
		if err != nil {
			return "", err
		}
		if nullable && !strings.HasSuffix(inner, "?") {
			inner += "?"
		}
		return inner, nil
	}
	if nullable && (t.Kind() == reflect.Map || t.Kind() == reflect.Slice) {
		inner, err := d.goTypeToSwiftValue(t, false)
		if err != nil {
			return "", err
		}
		return inner + "?", nil
	}
	if m := lookupSpecial(d.cfg, t); m != nil {
		return m.SwiftType, nil
	}
	if jsonByteSlice(t) {
		return "Data", nil
	}

	if _, ok := d.aliasNames[t.Name()]; ok {
		return t.Name(), nil
	}
	switch t.Kind() {
	case reflect.String:
		return "String", nil
	case reflect.Int, reflect.Int32, reflect.Int64, reflect.Uint64:
		return "Int", nil
	case reflect.Float64:
		return "Double", nil
	case reflect.Bool:
		return "Bool", nil
	case reflect.Slice:
		if isSDKPkg(d.cfg, t.PkgPath()) {
			return t.Name(), nil // Named slice.
		}
		e, err := d.goTypeToSwiftValue(t.Elem(), true)
		if err != nil {
			return "", err
		}
		return "[" + e + "]", nil
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return "", fmt.Errorf("generated Swift JSON maps require string keys: %s", t)
		}
		if isSDKPkg(d.cfg, t.PkgPath()) {
			return t.Name(), nil
		}
		k, err := d.goTypeToSwift(t.Key())
		if err != nil {
			return "", err
		}
		if k != "String" {
			return "", fmt.Errorf("generated Swift JSON maps require string keys: %s maps to %s", t, k)
		}
		v, err := d.goTypeToSwiftValue(t.Elem(), true)
		if err != nil {
			return "", err
		}
		return "[" + k + ": " + v + "]", nil
	case reflect.Struct:
		return t.Name(), nil
	default:
		return "", fmt.Errorf("goTypeToSwift: unhandled kind %s for %s", t.Kind(), t)
	}
}

// emitSwiftStruct writes a public Codable struct to b.
func (d *docRegistry[C]) emitSwiftStruct(b *strings.Builder, t reflect.Type) error {
	return d.emitSwiftStructVariant(b, t, false)
}

func (d *docRegistry[C]) emitSwiftStructVariant(b *strings.Builder, t reflect.Type, query bool) error {
	if doc := d.typeDoc[t.Name()]; doc != "" {
		b.WriteString(formatSwiftDoc(doc, ""))
	}
	name := t.Name()
	if query {
		name += "Query"
	}
	fmt.Fprintf(b, "public struct %s: Codable {\n", name)
	var swiftFields []swiftField
	hasRequiredNullable := false
	var codingKeys []string
	needCodingKeys := false
	fields, err := jsonFields(d.cfg, t)
	if err != nil {
		return err
	}
	names := make(map[string]struct{}, len(fields))
	for _, f := range fields {
		sf := f.field
		jsonName, opts := parseJSONTag(sf.Tag.Get("json"))
		if jsonName == "" {
			jsonName = sf.Name
		}
		omit := jsonOmittable(sf.Type, opts)
		isPtr := sf.Type.Kind() == reflect.Pointer
		swiftType, err := d.goTypeToSwift(sf.Type)
		if err != nil {
			return fmt.Errorf("%s.%s: %w", name, jsonName, err)
		}
		optional := omit
		if query {
			optional = isPtr || slices.Contains(opts, "omitempty") || slices.Contains(opts, "omitzero")
		}
		nullable := jsonNilable(sf.Type)
		if base, ok := strings.CutSuffix(swiftType, "?"); ok {
			swiftType = base
			nullable = true
		}
		presence := !query && jsonThreeState(d.cfg, sf.Type, opts)
		if !query && (presence || (nullable && !optional)) {
			hasRequiredNullable = true
		}
		rawSwiftName := swiftPropertyName(sf.Name, jsonName)
		if !isIdentifier(rawSwiftName) {
			return fmt.Errorf("invalid generated Swift property name %q for %s.%s", rawSwiftName, t, sf.Name)
		}
		if _, ok := names[rawSwiftName]; ok {
			return fmt.Errorf("duplicate generated Swift property name %q in %s", rawSwiftName, t)
		}
		names[rawSwiftName] = struct{}{}
		swiftName := swiftEscapeIdent(rawSwiftName)
		if rawSwiftName == jsonName {
			codingKeys = append(codingKeys, fmt.Sprintf("        case %s\n", swiftEscapeIdent(rawSwiftName)))
		} else {
			needCodingKeys = true
			codingKeys = append(codingKeys, fmt.Sprintf("        case %s = %q\n", swiftEscapeIdent(rawSwiftName), jsonName))
		}

		if fdocs, ok := d.fieldDoc[f.owner.Name()]; ok {
			if fdoc := fdocs[sf.Name]; fdoc != "" {
				b.WriteString(formatSwiftDoc(fdoc, "    "))
			}
		}
		swiftFields = append(swiftFields, swiftField{swiftName, swiftType, optional, nullable, presence})
		switch {
		case presence:
			fmt.Fprintf(b, "    public let %s: JSONPresence<%s>\n", swiftName, swiftType)
		case optional || nullable:
			fmt.Fprintf(b, "    public let %s: %s?\n", swiftName, swiftType)
		default:
			fmt.Fprintf(b, "    public let %s: %s\n", swiftName, swiftType)
		}
	}
	if needCodingKeys || hasRequiredNullable {
		b.WriteString("\n    private enum CodingKeys: String, CodingKey {\n")
		for _, key := range codingKeys {
			b.WriteString(key)
		}
		b.WriteString("    }\n")
	}
	{
		b.WriteString("\n    public init(")
		for i, f := range swiftFields {
			if i > 0 {
				b.WriteString(", ")
			}
			if f.presence {
				fmt.Fprintf(b, "%s: JSONPresence<%s> = .missing", f.name, f.typ)
			} else {
				fmt.Fprintf(b, "%s: %s", f.name, f.typ)
				if f.optional || f.nullable {
					b.WriteString("?")
				}
				if f.optional {
					b.WriteString(" = nil")
				}
			}
		}
		b.WriteString(") {\n")
		for _, f := range swiftFields {
			fmt.Fprintf(b, "        self.%s = %s\n", f.name, f.name)
		}
		b.WriteString("    }\n")
	}
	if hasRequiredNullable {
		b.WriteString("\n    public init(from decoder: Decoder) throws {\n        let c = try decoder.container(keyedBy: Self.CodingKeys.self)\n")
		for _, f := range swiftFields {
			switch {
			case f.presence:
				fmt.Fprintf(b, "        if !c.contains(.%s) { self.%s = .missing } else if try c.decodeNil(forKey: .%s) { self.%s = .null } else { self.%s = .value(try c.decode(%s.self, forKey: .%s)) }\n", f.name, f.name, f.name, f.name, f.name, f.typ, f.name)
			case f.optional:
				fmt.Fprintf(b, "        self.%s = try c.decodeIfPresent(%s.self, forKey: .%s)\n", f.name, f.typ, f.name)
			case f.nullable:
				fmt.Fprintf(b, "        self.%s = try c.decode(%s?.self, forKey: .%s)\n", f.name, f.typ, f.name)
			default:
				fmt.Fprintf(b, "        self.%s = try c.decode(%s.self, forKey: .%s)\n", f.name, f.typ, f.name)
			}
		}
		b.WriteString("    }\n\n    public func encode(to encoder: Encoder) throws {\n        var c = encoder.container(keyedBy: Self.CodingKeys.self)\n")
		for _, f := range swiftFields {
			if f.presence {
				fmt.Fprintf(b, "        switch self.%s { case .missing: break; case .null: try c.encodeNil(forKey: .%s); case .value(let value): try c.encode(value, forKey: .%s) }\n", f.name, f.name, f.name)
				continue
			}
			method := "encode"
			if f.optional {
				method = "encodeIfPresent"
			}
			fmt.Fprintf(b, "        try c.%s(self.%s, forKey: .%s)\n", method, f.name, f.name)
		}
		b.WriteString("    }\n")
	}
	b.WriteString("}\n")
	return nil
}

func (d *docRegistry[C]) writeSwiftTypes(outDir string, out *preparedOutput) error {
	var b strings.Builder
	b.WriteString("// Code generated by gen-api-sdk. DO NOT EDIT.\nimport Foundation\n\n")
	b.WriteString("/// ISO 8601 timestamp string (e.g. \"2026-04-13T12:00:00Z\").\n")
	b.WriteString("public typealias ISOTimestamp = String\n\n")
	b.WriteString(`/// A JSON field that may be omitted, null, or a value.
public enum JSONPresence<Value: Codable>: Codable {
    case missing
    case null
    case value(Value)

    public init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        self = container.decodeNil() ? .null : .value(try container.decode(Value.self))
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        switch self {
        case .missing: throw EncodingError.invalidValue(self, .init(codingPath: encoder.codingPath, debugDescription: "Missing fields must be omitted"))
        case .null: try container.encodeNil()
        case .value(let value): try container.encode(value)
        }
    }
}

`)

	// JSONValue: a Codable enum for arbitrary JSON (used for json.RawMessage / map[string]any fields).
	b.WriteString(`/// A Codable representation of an arbitrary JSON value.
public enum JSONValue: Codable, Equatable {
    case string(String)
    case number(Double)
    case bool(Bool)
    case object([String: JSONValue])
    case array([JSONValue])
    case null

    public init(from decoder: Decoder) throws {
        let c = try decoder.singleValueContainer()
        if c.decodeNil() { self = .null; return }
        if let v = try? c.decode(Bool.self) { self = .bool(v); return }
        if let v = try? c.decode(Double.self) { self = .number(v); return }
        if let v = try? c.decode(String.self) { self = .string(v); return }
        if let v = try? c.decode([String: JSONValue].self) { self = .object(v); return }
        if let v = try? c.decode([JSONValue].self) { self = .array(v); return }
        throw DecodingError.dataCorrupted(.init(codingPath: decoder.codingPath, debugDescription: "Unknown JSON value"))
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        switch self {
        case .string(let v): try c.encode(v)
        case .number(let v): try c.encode(v)
        case .bool(let v): try c.encode(v)
        case .object(let v): try c.encode(v)
        case .array(let v): try c.encode(v)
        case .null: try c.encodeNil()
        }
    }
}
`)

	// Structs with static cases for exhaustive switching.
	for i := range d.aliases {
		a := &d.aliases[i]
		b.WriteString("\n")
		// Struct declaration.
		fmt.Fprintf(&b, "public struct %s: Codable, Equatable, Hashable {\n", a.name)
		b.WriteString("    public let value: String\n\n")
		b.WriteString("    public init(_ value: String) { self.value = value }\n\n")
		// Known values.
		for _, c := range a.constants {
			fmt.Fprintf(&b, "    public static let %s = %s(%q)\n", a.shortName(c), a.name, c.value)
		}
		b.WriteString("\n")
		// Catch-all for forward compatibility.
		fmt.Fprintf(&b, "    public static func other(_ value: String) -> %s { %s(value) }\n\n", a.name, a.name)
		// Codable: encode/decode as a plain string.
		b.WriteString("    public init(from decoder: Decoder) throws {\n")
		b.WriteString("        let c = try decoder.singleValueContainer()\n")
		b.WriteString("        value = try c.decode(String.self)\n")
		b.WriteString("    }\n\n")
		b.WriteString("    public func encode(to encoder: Encoder) throws {\n")
		b.WriteString("        var c = encoder.singleValueContainer()\n")
		b.WriteString("        try c.encode(value)\n")
		b.WriteString("    }\n")
		b.WriteString("}\n")
	}
	if len(d.cfg.ErrorCodes) == 0 {
		b.WriteString("\npublic enum ErrorCodes {\n}\n")
	}

	// Structs.
	swStructs, err := d.discoverSwiftStructs()
	if err != nil {
		return err
	}

	// Named container type aliases.
	containers, err := collectNamedContainers(d.cfg)
	if err != nil {
		return err
	}
	for _, ns := range containers {
		b.WriteString("\n")
		if doc := d.typeDoc[ns.Name()]; doc != "" {
			b.WriteString(formatSwiftDoc(doc, ""))
		}
		if jsonByteSlice(ns) {
			fmt.Fprintf(&b, "public typealias %s = Data\n", ns.Name())
			continue
		}
		swElem, err := d.goTypeToSwiftValue(ns.Elem(), true)
		if err != nil {
			return fmt.Errorf("%s: %w", ns.Name(), err)
		}
		if ns.Kind() == reflect.Map {
			if ns.Key().Kind() != reflect.String {
				return fmt.Errorf("generated Swift JSON maps require string keys: %s", ns)
			}
			key, err := d.goTypeToSwift(ns.Key())
			if err != nil {
				return err
			}
			if key != "String" {
				return fmt.Errorf("generated Swift JSON maps require string keys: %s maps to %s", ns, key)
			}
			fmt.Fprintf(&b, "public typealias %s = [%s: %s]\n", ns.Name(), key, swElem)
		} else {
			fmt.Fprintf(&b, "public typealias %s = [%s]\n", ns.Name(), swElem)
		}
	}

	for _, ks := range swStructs {
		b.WriteString("\n")
		if ks.comment != "" {
			fmt.Fprintf(&b, "// %s\n\n", ks.comment)
		}
		if err := d.emitSwiftStruct(&b, ks.Type); err != nil {
			return err
		}
	}

	queryTypes := map[reflect.Type]struct{}{}
	for _, r := range d.cfg.Routes {
		if _, seen := queryTypes[r.Query]; r.Query != nil && !seen {
			queryTypes[r.Query] = struct{}{}
			b.WriteString("\n")
			if err := d.emitSwiftStructVariant(&b, r.Query, true); err != nil {
				return err
			}
		}
	}
	return out.write(filepath.Join(outDir, "Types.swift"), b.String())
}

// generateSwift generates Types.swift and ApiClient.swift in outDir.
func (d *docRegistry[C]) generateSwift(outDir string, out *preparedOutput) error {
	if err := d.writeSwiftTypes(outDir, out); err != nil {
		return err
	}
	return d.writeSwiftClient(outDir, out)
}

// definitions returns a schema for each named type in types and each
// string enum, keyed by type name.
func (d *docRegistry[C]) definitions(types []reflect.Type) (map[string]*jsonSchema, error) {
	schemas := map[string]*jsonSchema{}
	// The configured error-code enum may be declared outside the DTO graph.
	for i := range d.aliases {
		a := &d.aliases[i]
		s := &jsonSchema{Type: "string", Description: d.typeDoc[a.name]}
		var values []string
		for _, c := range a.constants {
			s.Enum = append(s.Enum, c.value)
			if c.doc != "" {
				values = append(values, "- `"+c.value+"`: "+strings.Join(strings.Fields(c.doc), " "))
			}
		}
		if len(values) != 0 {
			s.Description = strings.TrimLeft(s.Description+"\n\n"+strings.Join(values, "\n"), "\n")
		}
		schemas[a.name] = s
	}
	for _, t := range types {
		var s *jsonSchema
		switch {
		case t.Kind() == reflect.Slice && d.base64Bytes(t):
			s = &jsonSchema{Type: "string", ContentEncoding: "base64"}
		case t.Kind() == reflect.Slice:
			items, err := d.schema(t.Elem(), true)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", t.Name(), err)
			}
			s = &jsonSchema{Type: "array", Items: items}
		case t.Kind() == reflect.Map:
			var err error
			if s, err = d.mapSchema(t); err != nil {
				return nil, fmt.Errorf("%s: %w", t.Name(), err)
			}
		case t.Kind() == reflect.Struct:
			var err error
			if s, err = d.structSchema(t); err != nil {
				return nil, err
			}
		case t.Kind() == reflect.String:
			if _, ok := schemas[t.Name()]; ok {
				continue
			}
			s = &jsonSchema{Type: "string"}
		default:
			// Other named scalars are described inline by their kind.
			continue
		}
		if s.Description == "" {
			s.Description = d.typeDoc[t.Name()]
		}
		schemas[t.Name()] = s
	}
	return schemas, nil
}

// schema maps a Go type to a fresh schema following goTypeToDocValue:
// nullable admits null for pointers, slices, and maps. In a JSON storage
// schema, nullable marks a position that encoding/json/v2 reads null into,
// which admits null as described by [apispec.JSON].
func (d *docRegistry[C]) schema(t reflect.Type, nullable bool) (*jsonSchema, error) {
	if nullable && d.storage == apispec.JSON {
		if t.Kind() == reflect.Pointer {
			inner, err := d.schema(t.Elem(), false)
			if err != nil {
				return nil, err
			}
			return inner.orNull(), nil
		}
		s, err := d.schema(t, false)
		if err != nil {
			return nil, err
		}
		// An empty schema already admits null.
		if m := lookupSpecial(d.cfg, t); m != nil && (decodesOwnNull(t) || isEmptyJSONObject(m.JSONSchema)) {
			return s, nil
		}
		return s.orNull(), nil
	}
	nullable = nullable && d.storage == ""
	if t.Kind() == reflect.Pointer {
		inner, err := d.schema(t.Elem(), true)
		if err != nil {
			return nil, err
		}
		if nullable {
			inner = inner.orNull()
		}
		return inner, nil
	}
	if nullable && (t.Kind() == reflect.Slice || t.Kind() == reflect.Map) {
		inner, err := d.schema(t, false)
		if err != nil {
			return nil, err
		}
		return inner.orNull(), nil
	}
	if m := lookupSpecial(d.cfg, t); m != nil {
		if m.JSONSchema == "" {
			return &jsonSchema{Description: m.DocType}, nil
		}
		return &jsonSchema{raw: json.RawMessage(m.JSONSchema)}, nil
	}
	if t.Name() != "" && isSDKPkg(d.cfg, t.PkgPath()) {
		switch t.Kind() {
		case reflect.Slice, reflect.Map, reflect.String, reflect.Struct:
			return &jsonSchema{Ref: d.schemaRef(t.Name())}, nil
		default:
			// Named scalars are described inline by their kind.
		}
	}
	if d.base64Bytes(t) {
		s := &jsonSchema{Type: "string", ContentEncoding: "base64"}
		if t.Kind() == reflect.Array {
			// Padded base64 of exactly the array's length; the padding
			// distinguishes lengths that encode to as many characters.
			const c = "[A-Za-z0-9+/]"
			s.Pattern = fmt.Sprintf("^(%s{4}){%d}%s$", c, t.Len()/3, [...]string{"", c + "{2}==", c + "{3}="}[t.Len()%3])
		}
		return s, nil
	}
	switch t.Kind() {
	case reflect.String:
		return &jsonSchema{Type: "string"}, nil
	case reflect.Int, reflect.Int64:
		return &jsonSchema{Type: "integer", Format: "int64"}, nil
	case reflect.Int32:
		return &jsonSchema{Type: "integer", Format: "int32"}, nil
	case reflect.Int8:
		return &jsonSchema{Type: "integer", Minimum: new(math.MinInt8), Maximum: new(math.MaxInt8)}, nil
	case reflect.Int16:
		return &jsonSchema{Type: "integer", Minimum: new(math.MinInt16), Maximum: new(math.MaxInt16)}, nil
	case reflect.Uint8:
		return &jsonSchema{Type: "integer", Minimum: new(0), Maximum: new(math.MaxUint8)}, nil
	case reflect.Uint16:
		return &jsonSchema{Type: "integer", Minimum: new(0), Maximum: new(math.MaxUint16)}, nil
	case reflect.Uint32:
		return &jsonSchema{Type: "integer", Minimum: new(0), Maximum: new(math.MaxUint32)}, nil
	case reflect.Uint, reflect.Uint64:
		return &jsonSchema{Type: "integer", Minimum: new(0)}, nil
	case reflect.Float32:
		return &jsonSchema{Type: "number", Format: "float"}, nil
	case reflect.Float64:
		return &jsonSchema{Type: "number", Format: "double"}, nil
	case reflect.Bool:
		return &jsonSchema{Type: "boolean"}, nil
	case reflect.Slice:
		items, err := d.schema(t.Elem(), true)
		if err != nil {
			return nil, err
		}
		return &jsonSchema{Type: "array", Items: items}, nil
	case reflect.Array:
		items, err := d.schema(t.Elem(), true)
		if err != nil {
			return nil, err
		}
		return &jsonSchema{Type: "array", Items: items, MinItems: new(t.Len()), MaxItems: new(t.Len())}, nil
	case reflect.Map:
		return d.mapSchema(t)
	case reflect.Struct:
		// Clients name a struct outside SDKPackagePaths without declaring it.
		return &jsonSchema{Description: "Undeclared Go type " + t.String() + "."}, nil
	default:
		return nil, fmt.Errorf("unhandled kind %s for %s", t.Kind(), t)
	}
}

// mapSchema describes a map's values and, in a storage schema, its keys
// unless they are plain strings: integers by their decimal form and size as
// format, and a named string type or a SpecialTypes entry by its schema.
func (d *docRegistry[C]) mapSchema(t reflect.Type) (*jsonSchema, error) {
	values, err := d.schema(t.Elem(), true)
	if err != nil {
		return nil, err
	}
	s := &jsonSchema{Type: "object", AdditionalProperties: values}
	if d.storage == "" {
		return s, nil
	}
	k := t.Key()
	if lookupSpecial(d.cfg, k) != nil || k.Kind() == reflect.String && k.PkgPath() != "" {
		s.PropertyNames, err = d.schema(k, false)
		return s, err
	}
	switch k.Kind() {
	case reflect.Int, reflect.Int64:
		s.PropertyNames = &jsonSchema{Type: "string", Format: "int64", Pattern: "^-?[0-9]+$"}
	case reflect.Int8, reflect.Int16, reflect.Int32:
		s.PropertyNames = &jsonSchema{Type: "string", Format: k.Kind().String(), Pattern: "^-?[0-9]+$"}
	case reflect.Uint, reflect.Uint64:
		s.PropertyNames = &jsonSchema{Type: "string", Format: "uint64", Pattern: "^[0-9]+$"}
	case reflect.Uint8, reflect.Uint16, reflect.Uint32:
		s.PropertyNames = &jsonSchema{Type: "string", Format: k.Kind().String(), Pattern: "^[0-9]+$"}
	case reflect.String:
		// Any string is a valid key.
	default:
		return nil, fmt.Errorf("unsupported map key type %s", k)
	}
	return s, nil
}

func (d *docRegistry[C]) structSchema(t reflect.Type) (*jsonSchema, error) {
	fields, err := d.schemaFields(t)
	if err != nil {
		return nil, err
	}
	s := &jsonSchema{Type: "object", Description: d.typeDoc[t.Name()]}
	for _, f := range fields {
		prop, err := d.schema(f.field.Type, f.nullable)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", t.Name(), f.name, err)
		}
		if s.Properties == nil {
			s.Properties = map[string]*jsonSchema{}
		}
		s.Properties[f.name] = prop.withDescription(d.fieldDoc[f.owner.Name()][f.field.Name])
		if !f.optional {
			s.Required = append(s.Required, f.name)
		}
	}
	return s, nil
}

// rootSchema describes a JSON document root like routeJSONType: a root
// that encodes as null admits null, and an array root is itself nullable.
func (d *docRegistry[C]) rootSchema(t reflect.Type, array bool) (*jsonSchema, error) {
	s, err := d.schema(t, false)
	if err != nil {
		return nil, err
	}
	if jsonNilable(t) {
		s = s.orNull()
	}
	if array {
		s = &jsonSchema{Type: []string{"array", "null"}, Items: s}
	}
	return s, nil
}

// eventSchema describes each parsed server-sent event. The primary
// payload uses the default message event, whose event field is absent or
// "message"; each named event requires its event field.
func (d *docRegistry[C]) eventSchema(r *apispec.Route, primary *jsonSchema) (*jsonSchema, error) {
	s := &jsonSchema{
		Type: "object",
		Properties: map[string]*jsonSchema{
			"data":  {Type: "string"},
			"event": {Type: "string"},
			"id":    {Type: "string"},
			"retry": {Type: "integer", Minimum: new(0)},
		},
		Required: []string{"data"},
		OneOf: []*jsonSchema{{Properties: map[string]*jsonSchema{
			"event": {Const: "message"},
			"data":  {ContentMediaType: "application/json", ContentSchema: primary},
		}}},
	}
	for _, e := range r.SSEEvents {
		alt := &jsonSchema{Properties: map[string]*jsonSchema{"event": {Const: e.Name}}, Required: []string{"event"}}
		if e.Resp != nil {
			payload, err := d.rootSchema(e.Resp, false)
			if err != nil {
				return nil, fmt.Errorf("event %q: %w", e.Name, err)
			}
			alt.Properties["data"] = &jsonSchema{ContentMediaType: "application/json", ContentSchema: payload}
		}
		s.OneOf = append(s.OneOf, alt)
	}
	return s, nil
}

// validateSDKTypes owns generated names and the selected targets' cycle policies.
func (d *docRegistry[C]) validateSDKTypes(out outputPaths) error {
	v, err := newSDKTypeValidator(d, out)
	if err != nil {
		return err
	}
	if err := v.names(); err != nil {
		return err
	}
	return v.cycles()
}

// kotlinRootBytesSerializer explicitly selects Go base64 serialization for
// root byte containers, including nested containers.
func (d *docRegistry[C]) kotlinRootBytesSerializer(t reflect.Type) (string, bool) {
	if lookupSpecial(d.cfg, t) != nil {
		return "", false
	}
	if t.Kind() == reflect.Pointer {
		return d.kotlinRootBytesSerializer(t.Elem())
	}
	if jsonByteSlice(t) {
		return "ByteStringSerializer.nullable", true
	}
	switch t.Kind() {
	case reflect.Slice:
		if inner, ok := d.kotlinRootBytesSerializer(t.Elem()); ok {
			return "ListSerializer(" + inner + ").nullable", true
		}
	case reflect.Map:
		if inner, ok := d.kotlinRootBytesSerializer(t.Elem()); ok {
			key, err := d.goTypeToKotlin(t.Key())
			if err != nil {
				return "", false
			}
			return "MapSerializer(serializer<" + key + ">(), " + inner + ").nullable", true
		}
	default:
	}
	return "", false
}

// base64Bytes reports whether the encoder of d writes t as a base64 string:
// in a JSON storage schema, encoding/json/v2 does for a slice or an array of
// unnamed bytes; otherwise encoding/json does as described by [jsonByteSlice].
func (d *docRegistry[C]) base64Bytes(t reflect.Type) bool {
	if d.storage != apispec.JSON {
		return jsonByteSlice(t)
	}
	return (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) && t.Elem().Kind() == reflect.Uint8 && t.Elem().PkgPath() == ""
}

// schemaFields returns the fields of struct t that the storage format reads and
// writes, as described by [storageFields], or for an SDK the fields
// encoding/json reads and writes.
func (d *docRegistry[C]) schemaFields(t reflect.Type) ([]schemaField, error) {
	if d.storage != "" {
		return storageFields(d.storage, t)
	}
	fields, err := jsonFields(d.cfg, t)
	if err != nil {
		return nil, err
	}
	out := make([]schemaField, len(fields))
	for i, f := range fields {
		name, opts := parseJSONTag(f.field.Tag.Get("json"))
		if name == "" {
			name = f.field.Name
		}
		omittable := jsonOmittable(f.field.Type, opts)
		nullable := !omittable || jsonThreeState(d.cfg, f.field.Type, opts)
		out[i] = schemaField{field: f.field, owner: f.owner, name: name, optional: omittable, nullable: nullable}
	}
	return out, nil
}

type jsonField struct {
	field reflect.StructField
	owner reflect.Type
	index []int
}

type jsonFieldCandidate struct {
	jsonField

	name   string
	tagged bool
}

// comparePriority orders c before o by encoding/json dominance.
func (c *jsonFieldCandidate) comparePriority(o *jsonFieldCandidate) int {
	if n := cmp.Compare(len(c.index), len(o.index)); n != 0 {
		return n
	}
	if c.tagged == o.tagged {
		return 0
	}
	if c.tagged {
		return -1
	}
	return 1
}

type jsonFieldChoice struct {
	index    int
	conflict bool
}

// jsonFields applies encoding/json's embedded-field name precedence. Embedded
// pointers are rejected because their promoted fields may all be absent.
//
// TODO: SDK DTOs still follow encoding/json v1 field selection here, while
// storage schemas follow v2 through jsonV2Fields in storage.go. For example,
// jsonFields ignores v2's embed option, which flattens a named field. Decide whether SDK DTOs move to v2 rules, then merge the two
// selections; generated SDK output and API compatibility must not change for
// existing consumers unless they move too.
func jsonFields[C ~string](cfg *apispec.Config[C], t reflect.Type) ([]jsonField, error) {
	var candidates []jsonFieldCandidate
	seen := map[reflect.Type]struct{}{t: {}}
	var walk func(reflect.Type, []int) error
	walk = func(owner reflect.Type, parent []int) error {
		for sf := range owner.Fields() {
			index := append(slices.Clone(parent), sf.Index...)
			base := sf.Type
			if base.Kind() == reflect.Pointer {
				base = base.Elem()
			}
			if sf.Tag.Get("json") == "-" || (!sf.IsExported() && (!sf.Anonymous || base.Kind() != reflect.Struct)) {
				continue
			}
			name, opts := parseJSONTag(sf.Tag.Get("json"))
			if slices.Contains(opts, "string") {
				return fmt.Errorf("%s.%s: json option string is not supported; use an explicit string wire field", owner, sf.Name)
			}
			tagged := name != ""
			if sf.Anonymous && name == "" && base.Kind() == reflect.Struct {
				if sf.Type.Kind() == reflect.Pointer {
					return fmt.Errorf("%s.%s: embedded pointer fields may be absent from JSON; embed by value or give the field a JSON name", owner, sf.Name)
				}
				if !isSDKPkg(cfg, base.PkgPath()) {
					return fmt.Errorf("%s.%s: embedded struct package %q is not an SDK package; add it to SDKPackagePaths or give the field a JSON name", owner, sf.Name, base.PkgPath())
				}
				if _, ok := seen[base]; !ok {
					seen[base] = struct{}{}
					if err := walk(base, index); err != nil {
						return err
					}
					delete(seen, base)
				}
				continue
			}
			if name == "" {
				name = sf.Name
			}
			candidates = append(candidates, jsonFieldCandidate{jsonField{sf, owner, index}, name, tagged})
		}
		return nil
	}
	if err := walk(t, nil); err != nil {
		return nil, err
	}

	// At the shallowest depth, an explicitly tagged field wins. Equal-priority
	// fields conflict, so encoding/json omits that name entirely.
	best := make(map[string]jsonFieldChoice, len(candidates))
	for i, field := range candidates {
		prior, ok := best[field.name]
		if !ok {
			best[field.name] = jsonFieldChoice{index: i}
			continue
		}
		switch field.comparePriority(&candidates[prior.index]) {
		case -1:
			best[field.name] = jsonFieldChoice{index: i}
		case 0:
			prior.conflict = true
			best[field.name] = prior
		}
	}
	fields := make([]jsonField, 0, len(best))
	for i, field := range candidates {
		if selected := best[field.name]; selected.index == i && !selected.conflict {
			fields = append(fields, field.jsonField)
		}
	}
	return fields, nil
}

// routeQueryFields resolves query tags on the DTO's visible JSON fields.
func routeQueryFields[C ~string](cfg *apispec.Config[C], r *apispec.Route) ([]queryField, error) {
	if r.Query == nil {
		return nil, nil
	}
	fields, err := jsonFields(cfg, r.Query)
	if err != nil {
		return nil, err
	}
	var walk func(reflect.Type, []int, []reflect.Type) error
	walk = func(owner reflect.Type, parent []int, active []reflect.Type) error {
		for sf := range owner.Fields() {
			index := append(slices.Clone(parent), sf.Index...)
			if name := sf.Tag.Get("query"); name != "" && name != "-" {
				visible := slices.ContainsFunc(fields, func(f jsonField) bool { return slices.Equal(f.index, index) })
				if !visible {
					return fmt.Errorf("%s.%s: query field %q is not visible in JSON", owner, sf.Name, name)
				}
			}
			base := sf.Type
			if base.Kind() == reflect.Pointer {
				base = base.Elem()
			}
			jsonName, _ := parseJSONTag(sf.Tag.Get("json"))
			if sf.Anonymous && base.Kind() == reflect.Struct && (jsonName == "" || sf.Tag.Get("json") == "-") && !slices.Contains(active, base) {
				if err := walk(base, index, append(slices.Clone(active), base)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(r.Query, nil, []reflect.Type{r.Query}); err != nil {
		return nil, err
	}
	var result []queryField
	var names []string
	for _, f := range fields {
		name := f.field.Tag.Get("query")
		if name == "" || name == "-" {
			continue
		}
		if !isIdentifier(name) || slices.Contains(names, name) {
			return nil, fmt.Errorf("invalid or duplicate query field %q", name)
		}
		names = append(names, name)
		jsonName, _ := parseJSONTag(f.field.Tag.Get("json"))
		if jsonName == "" {
			jsonName = f.field.Name
		}
		result = append(result, queryField{name, jsonName, f.field, f.owner})
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("query type %s has no query-tagged JSON fields", r.Query)
	}
	return result, nil
}

// schemaField is a struct field as a format encodes it.
type schemaField struct {
	field    reflect.StructField
	owner    reflect.Type // The struct that declares the field.
	name     string
	optional bool // A writer may omit the field.
	nullable bool // A writer may encode the field as null.
}

// snakeToPascal converts SCREAMING_SNAKE_CASE to PascalCase ("BAD_REQUEST" → "BadRequest").
func snakeToPascal(s string) string {
	parts := strings.Split(s, "_")
	for i, p := range parts {
		lower := strings.ToLower(p)
		if lower != "" {
			parts[i] = strings.ToUpper(lower[:1]) + lower[1:]
		}
	}
	return strings.Join(parts, "")
}

func kotlinPropertyName(fieldName, jsonName string) string {
	if isIdentifier(jsonName) {
		return jsonName
	}
	return lowerFirstFieldName(fieldName)
}

func swiftPropertyName(fieldName, jsonName string) string {
	if isIdentifier(jsonName) {
		return jsonName
	}
	return lowerFirstFieldName(fieldName)
}

func lowerFirstFieldName(fieldName string) string {
	if fieldName == "" {
		return "value"
	}
	return strings.ToLower(fieldName[:1]) + fieldName[1:]
}

// needsSerialName returns true when the JSON name contains a run of two or
// more consecutive uppercase ASCII letters (e.g. "repoURL", "sessionID",
// "costUSD", "durationAPIMs"). Kotlin properties use these names as-is, but
// kotlinx.serialization would mangle them without an explicit @SerialName.
func needsSerialName(name string) bool {
	consecutive := 0
	for _, r := range name {
		if unicode.IsUpper(r) {
			consecutive++
			if consecutive >= 2 {
				return true
			}
		} else {
			consecutive = 0
		}
	}
	return false
}

// parseJSONTag splits a json struct tag value into name and options.
func parseJSONTag(tag string) (name string, opts []string) {
	name, rest, ok := strings.Cut(tag, ",")
	if !ok || rest == "" {
		return name, nil
	}
	return name, strings.Split(rest, ",")
}

// docGroupRoutes groups routes by categoryName(), preserving first-seen order.
func docGroupRoutes(routes []apispec.Route) []docRouteGroup {
	seen := map[string]int{} // category name → index in result
	var result []docRouteGroup
	for i := range routes {
		r := &routes[i]
		cat := routeCategoryName(r)
		if idx, ok := seen[cat]; ok {
			result[idx].routes = append(result[idx].routes, *r)
		} else {
			seen[cat] = len(result)
			result = append(result, docRouteGroup{name: cat, routes: []apispec.Route{*r}})
		}
	}
	return result
}

// tsObjectKey returns a TypeScript object property key for jsonName.
func tsObjectKey(jsonName string) string {
	if jsonName == "__proto__" {
		return `["__proto__"]`
	}
	if isIdentifier(jsonName) {
		return jsonName
	}
	return fmt.Sprintf("%q", jsonName)
}

// swiftEscapeIdent wraps name in backticks if it is a Swift reserved word.
func swiftEscapeIdent(name string) string {
	if _, ok := swiftReservedWords[name]; ok {
		return "`" + name + "`"
	}
	return name
}

// tsFieldBinding pairs a json field name with the TypeScript expression
// used to validate it in a discriminated union dispatch.
type tsFieldBinding struct {
	jsonName string
	expr     string
	optional bool
}

// swiftField holds generated Swift declaration and Codable metadata.
type swiftField struct {
	name, typ                    string
	optional, nullable, presence bool
}

// kotlinField holds parsed information about a single struct field for Kotlin
// code generation.
type kotlinField struct {
	jsonName   string // JSON key from the struct tag.
	ktName     string // Kotlin property name (same as jsonName).
	ktType     string // Kotlin type (e.g. "String", "List<Foo>").
	nullable   bool   // Whether the field type admits null.
	optional   bool   // Whether an omitted field uses a default.
	presence   bool   // The field can be absent, null, or a value.
	serialName string // Non-empty when @SerialName annotation is needed.
	doc        string // Go field documentation comment.
}

// writeDecl writes a single "val name: Type" (with optional "? = null").
func (f *kotlinField) writeDecl(b *strings.Builder) {
	if f.optional {
		b.WriteString("@kotlinx.serialization.EncodeDefault(kotlinx.serialization.EncodeDefault.Mode.NEVER) ")
	}
	if f.presence {
		fmt.Fprintf(b, "val %s: JSONPresence<%s> = JSONPresence.Missing", f.ktName, f.ktType)
		return
	}
	fmt.Fprintf(b, "val %s: %s", f.ktName, f.ktType)
	if f.nullable {
		b.WriteString("?")
	}
	if f.optional {
		b.WriteString(" = null")
	}
}

// kotlinFields are the Kotlin properties of one struct, in declaration order.
type kotlinFields []kotlinField

// needBlock reports whether any field requires its own line.
func (fs kotlinFields) needBlock() bool {
	for _, f := range fs {
		if f.serialName != "" || f.doc != "" || f.presence {
			return true
		}
	}
	return false
}

type docRouteGroup struct {
	name   string
	routes []apispec.Route
}

// sdkType wraps a reflect.Type with an optional section comment that
// appears before the struct in the generated output.
type sdkType struct {
	Type    reflect.Type
	comment string // Emitted as `// comment` before the struct.
}

func isIdentifier(name string) bool {
	return identifierRe.MatchString(name)
}

func extractPathParams(path string) []string {
	matches := pathParamRe.FindAllStringSubmatch(path, -1)
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m[1]
	}
	return out
}
