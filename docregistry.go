// Documentation registry and SDK output generation methods.

package apisdkgen

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"go/ast"
	"go/doc/comment"
	"go/parser"
	"go/token"
	"html"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode"

	"github.com/maruel/apisdkgen/apispec"
)

// docRegistry holds parsed documentation extracted from Go source files.
type docRegistry[C ~string] struct {
	protobufPackage   string
	protobufResponses []protobufMessage
	cfg               *apispec.Config[C]
	typeDoc           map[string]string            // Go type name → doc comment text
	typeFile          map[string]string            // Go type name → source filename (e.g. "events.go")
	fieldDoc          map[string]map[string]string // Go type name → Go field name → doc comment text
	aliases           []aliasInfo                  // named-string types with their constants
	aliasNames        map[string]struct{}          // set of alias type names for all target languages
	// queryOnly holds the SDK types that only query DTOs reach. No JSON encoder
	// writes them, so their omitempty options are not rejected.
	queryOnly map[reflect.Type]struct{}
	// storage is the format of a storage schema, or empty for SDK outputs.
	storage apispec.Format
}

// loadDocsInDir parses Go source files in dir and extracts documentation
// comments, source file tracking, and the string enums among types, then
// attaches the immutable configuration and merges its configured error-code
// alias.
func loadDocsInDir[C ~string](dir string, cfg *apispec.Config[C], types []reflect.Type) (*docRegistry[C], error) {
	needed := map[string]struct{}{}
	for _, t := range types {
		if t.Kind() == reflect.String {
			needed[typeName(t)] = struct{}{}
		}
	}
	codeName := ""
	if len(cfg.ErrorCodes) != 0 {
		codeName = reflect.TypeFor[C]().Name()
		needed[codeName] = struct{}{}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	reg := &docRegistry[C]{
		cfg:      cfg,
		typeDoc:  map[string]string{},
		typeFile: map[string]string{},
		fieldDoc: map[string]map[string]string{},
	}

	// Pass 1: collect struct types and string alias declarations.
	stringAliases := map[string]struct{}{}
	for _, file := range files {
		reg.addTypeDecls(fset, file, stringAliases)
	}
	if err := reg.addAPIDTODocs(fset, types); err != nil {
		return nil, err
	}

	// Resolve only constants belonging to reachable string aliases. Other
	// declarations remain available as references without requiring a complete
	// type-checkable consumer package.
	resolver := stringConstResolver{aliases: stringAliases, declarations: map[string]stringConstDecl{}, values: map[string]stringConstValue{}, active: map[string]struct{}{}}
	var names []string
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			var prior *ast.ValueSpec
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec) //nolint:forcetypeassert // Const declarations contain only value specs.
				value := vs
				if len(vs.Values) == 0 {
					value = prior
				} else {
					prior = vs
				}
				if value == nil || len(value.Values) != len(vs.Names) {
					return nil, fmt.Errorf("invalid constant declaration at %s", fset.Position(vs.Pos()))
				}
				for i, name := range vs.Names {
					if name.Name == "_" {
						continue
					}
					resolver.declarations[name.Name] = stringConstDecl{expr: value.Values[i], typ: value.Type, doc: valueSpecDoc(gen, vs)}
					names = append(names, name.Name)
				}
			}
		}
	}
	aliasConsts := map[string][]aliasConstant{}
	for _, name := range names {
		typ := resolver.constantType(name, map[string]struct{}{})
		if _, ok := needed[typ]; !ok || typ == codeName {
			continue
		}
		v, err := resolver.resolve(name)
		if err != nil {
			return nil, fmt.Errorf("string constant %s: %w", name, err)
		}
		aliasConsts[v.typeName] = append(aliasConsts[v.typeName], aliasConstant{name: name, value: v.value, doc: resolver.declarations[name].doc})
	}

	// Build aliases in sorted order for deterministic output.
	aliasNames := slices.Sorted(maps.Keys(stringAliases))
	for _, name := range aliasNames {
		if _, ok := needed[name]; !ok {
			continue
		}
		reg.aliases = append(reg.aliases, aliasInfo{
			name:      name,
			constants: aliasConsts[name],
		})
	}

	reg.aliasNames = map[string]struct{}{}
	for _, a := range reg.aliases {
		reg.aliasNames[a.name] = struct{}{}
	}

	if err := reg.addConfiguredErrorCodeAlias(); err != nil {
		return nil, fmt.Errorf("configuring error-code type: %w", err)
	}
	return reg, nil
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
			name:  typeName(t) + snakeToPascal(string(code)),
			value: string(code),
		}
	}
	for i := range d.aliases {
		if d.aliases[i].name == typeName(t) {
			d.aliases[i].constants = constants
			return nil
		}
	}
	d.aliases = append(d.aliases, aliasInfo{name: typeName(t), constants: constants})
	d.aliasNames[typeName(t)] = struct{}{}
	if d.typeDoc[typeName(t)] == "" {
		d.typeDoc[typeName(t)] = "ErrorCode is a machine-readable API error identifier."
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
	literal := nativeStringLiteral(value, Kotlin)
	if name := d.errorCodeTypeName(); name != "" {
		return fmt.Sprintf("%s.Other(%s)", name, literal)
	}
	return literal
}

func (d *docRegistry[C]) swiftErrorCodeType() string {
	if name := d.errorCodeTypeName(); name != "" {
		return name
	}
	return "String"
}

func (d *docRegistry[C]) swiftUnknownErrorCode(value string) string {
	literal := nativeStringLiteral(value, Swift)
	if name := d.errorCodeTypeName(); name != "" {
		return fmt.Sprintf("%s.other(%s)", name, literal)
	}
	return literal
}

// discoverValidatedStructs returns structs reachable from route responses and
// named-event payloads in stable discovery order.
func (d *docRegistry[C]) discoverValidatedStructs() ([]sdkType, error) {
	seeds := validatedRootTypes(d.cfg)
	order, err := walkSDKTypes(d.cfg, seeds)
	if err != nil {
		return nil, err
	}
	order = slices.DeleteFunc(order, func(t reflect.Type) bool { return t.Kind() != reflect.Struct })
	for _, t := range seeds {
		if special := lookupSpecial(d.cfg, t); special != nil && special.TSSource != "" && !slices.Contains(order, t) {
			if special.TSValidate == "" {
				return nil, fmt.Errorf("response type %s requires TSValidate", t)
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
		result[i] = sdkType{Type: t, comment: d.cfg.SectionComments[typeName(t)]}
	}
	return result, nil
}

func (d *docRegistry[C]) writeKotlinClient(outDir string, out *preparedOutput) error {
	var b strings.Builder
	errorModel := clientErrorModel(d.cfg)
	hasProtobuf := len(d.protobufResponses) != 0

	// Static header and imports.
	b.WriteString("// Code generated by apisdkgen. DO NOT EDIT.\n")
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
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.sse.EventSource
import okhttp3.sse.EventSourceListener
import okhttp3.sse.EventSources
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException
`)
	// A root of an apidto time type names its Kotlin type in this file.
	roots := routeSeedTypes(d.cfg, false)
	if slices.Contains(roots, apidtoDurationType) {
		b.WriteString("import kotlin.time.Duration\n")
	}
	if protobufHasField(d.protobufResponses, apidtoDurationType) {
		b.WriteString("import kotlin.time.Duration.Companion.milliseconds\n")
	}
	if slices.Contains(roots, apidtoTimeType) {
		b.WriteString("import kotlin.time.Instant\n")
	}
	b.WriteString(`
class ApiException(
    val statusCode: Int,
`)
	fmt.Fprintf(&b, "    val code: %s,\n", d.kotlinErrorCodeType())
	b.WriteString(`    message: String,
    val details: Map<String, kotlinx.serialization.json.JsonElement>? = null,
    // The response's raw Retry-After header: delay seconds or an HTTP date.
    val retryAfter: String? = null,
    // The X-Request-ID that the server echoed or, without one, that the call sent; the server logs the cause under it.
    val requestId: String? = null,
) : Exception(message)

class ApiClient(
    baseURL: String,
    private val tokenProvider: (() -> String?)? = null,
    private val httpClient: OkHttpClient = OkHttpClient(),
    // Optional UTF-8 limit for named SSE lines and accumulated event data; null accepts any event size.
    private val maxSSEEventBytes: Long? = null,
`)
	if hasProtobuf {
		b.WriteString(`    // Prefer protobuf for supported endpoints, with JSON fallback.
    private val preferProtobuf: Boolean,
`)
	}
	b.WriteString(`) {
`)
	if hasProtobuf {
		b.WriteString(`    constructor(
        baseURL: String,
        tokenProvider: (() -> String?)? = null,
        httpClient: OkHttpClient = OkHttpClient(),
        maxSSEEventBytes: Long? = null,
    ) : this(baseURL, tokenProvider, httpClient, maxSSEEventBytes, preferProtobuf = false)

`)
	}
	b.WriteString(`    init { require(maxSSEEventBytes == null || maxSSEEventBytes >= 0) }
    private val baseURL: String = baseURL.trimEnd('/')
    private val json = Json { ignoreUnknownKeys = true }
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

    private suspend inline fun <reified T> request(method: String, path: String, body: String? = null, headers: Map<String, String> = emptyMap(), `)
	if hasProtobuf {
		b.WriteString("protobufResponse: Pair<String, (ByteArray) -> T>? = null, ")
	}
	b.WriteString(`crossinline decode: (String) -> T = { json.decodeFromString<T>(it) }): T {
        val url = "$baseURL$path"
        val needsBody = method in listOf("POST", "PUT", "PATCH")
        // OkHttp replaces the request header when the body declares its own media type.
        val requestBody = body?.toRequestBody() ?: if (needsBody) "".toRequestBody() else null
        val request = Request.Builder()
            .url(url)
            .method(method, requestBody)
            .header("Accept", `)
	if hasProtobuf {
		b.WriteString(`if (preferProtobuf && protobufResponse != null) "application/protobuf, application/json;q=0.9" else `)
	}
	b.WriteString(`"application/json")
            .apply {
                if (body != null) header("Content-Type", "application/json")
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
`)
	if !hasProtobuf {
		b.WriteString(`                            val responseBody = resp.body?.string() ?: ""
`)
	}
	b.WriteString(`                            if (!resp.isSuccessful) {
`)
	if hasProtobuf {
		b.WriteString(`                                val responseBody = resp.body?.string() ?: ""
`)
	}
	b.WriteString(`                                val requestId = resp.header("X-Request-ID") ?: request.header("X-Request-ID")
                                val failure = try {
`)
	fmt.Fprintf(&b, "                                    val err = json.decodeFromString<%s>(responseBody)\n", errorModel.TypeName)
	fmt.Fprintf(&b, "                                    ApiException(resp.code, %s, %s, %s, resp.header(\"Retry-After\"), requestId)\n", errorModel.KTCodeExpr, errorModel.KTMessageExpr, errorModel.KTDetailsExpr)
	b.WriteString(`                                } catch (_: Exception) {
`)
	fmt.Fprintf(&b, "                                    ApiException(resp.code, %s, responseBody, retryAfter = resp.header(\"Retry-After\"), requestId = requestId)\n", d.kotlinUnknownErrorCode("UNKNOWN"))
	b.WriteString(`                                }
                                throw failure
                            }
`)
	if hasProtobuf {
		b.WriteString(`                            val mediaType = resp.header("Content-Type")?.substringBefore(';')?.trim()
                            if (protobufResponse != null && mediaType.equals("application/protobuf", ignoreCase = true)) {
                                val (message, decodeProtobuf) = protobufResponse
                                if (resp.headers.values("Protobuf-Message").singleOrNull() != message) {
                                    throw java.io.IOException("Invalid Protobuf-Message header, expected $message")
                                }
                                decodeProtobuf(resp.body?.bytes() ?: ByteArray(0))
                            } else {
                                decode(resp.body?.string() ?: "")
                            }
`)
	} else {
		b.WriteString(`                            decode(responseBody)
`)
	}
	b.WriteString(`                        }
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

	d.writeKotlinProtobufDecoders(&b)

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
        val requestBody = body?.toRequestBody()
            ?: if (method in listOf("PATCH", "POST", "PROPPATCH", "PUT", "REPORT")) "".toRequestBody() else null
        val request = Request.Builder()
            .url("$baseURL$path")
            .header("Accept", "text/event-stream")
            .header("X-Request-ID", randomID())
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
        requestId = response.header("X-Request-ID") ?: response.request.header("X-Request-ID"),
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
            .header("X-Request-ID", randomID())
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
		w.writeKotlinReconnectingFunc(d.rootType(Kotlin))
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

func (d *docRegistry[C]) writeKotlinProtobufDecoders(b *strings.Builder) {
	if len(d.protobufResponses) == 0 {
		return
	}
	b.WriteString(kotlinProtobufReader)
	if protobufHasField(d.protobufResponses, protobufTimeTypes...) {
		b.WriteString(kotlinProtobufTimeParts)
	}
	for i := range d.protobufResponses {
		msg := &d.protobufResponses[i]
		name := typeName(msg.Type)
		fmt.Fprintf(b, "    private fun decode%sProtobuf(reader: ProtobufResponseReader): %s {\n", name, name)
		var cases, args strings.Builder
		for j := range msg.Fields {
			field := &msg.Fields[j]
			local := fmt.Sprintf("field%d", field.Number)
			value := local
			switch {
			case field.Repeated:
				elem := typeName(field.Type.Elem())
				read := "decode" + elem + "Protobuf(reader.readMessage(wire))"
				if field.stringZero != nil {
					elem = "String"
					_, read = field.kotlinProtobufScalar()
				}
				fmt.Fprintf(b, "        val %s = mutableListOf<%s>()\n", local, elem)
				fmt.Fprintf(&cases, "                %d -> %s.add(%s)\n", field.Number, local, read)
			case field.isTime():
				fmt.Fprintf(b, "        val %s = ProtobufTimeParts()\n", local)
				fmt.Fprintf(&cases, "                %d -> %s.merge(reader.readMessage(wire))\n", field.Number, local)
				if field.Type == apidtoTimeType {
					value = "kotlin.time.Instant.fromEpochMilliseconds(" + local + ".milliseconds(timestamp = true))"
				} else {
					value = local + ".milliseconds(timestamp = false).milliseconds"
				}
			default:
				zero, read := field.kotlinProtobufScalar()
				if field.OmitZero || field.Type.Kind() == reflect.Pointer {
					fmt.Fprintf(b, "        var %s: String? = null\n", local)
					if field.stringZero == nil {
						read += ".takeUnless { it.isEmpty() }"
					}
				} else {
					fmt.Fprintf(b, "        var %s = %s\n", local, zero)
				}
				fmt.Fprintf(&cases, "                %d -> %s = %s\n", field.Number, local, read)
			}
			fmt.Fprintf(&args, "            %s = %s,\n", kotlinPropertyName(field.GoName, field.Name), value)
		}
		b.WriteString(`        while (reader.hasNext) {
            val tag = reader.readTag()
`)
		if cases.Len() != 0 {
			b.WriteString(`            val wire = tag and 7
            when (tag ushr 3) {
`)
			b.WriteString(cases.String())
			b.WriteString(`                else -> reader.skip(tag)
            }
`)
		} else {
			b.WriteString("            reader.skip(tag)\n")
		}
		b.WriteString("        }\n")
		if args.Len() == 0 {
			fmt.Fprintf(b, "        return %s()\n", name)
		} else {
			fmt.Fprintf(b, "        return %s(\n%s        )\n", name, args.String())
		}
		b.WriteString("    }\n\n")
	}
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
		result[i] = sdkType{Type: t, comment: d.cfg.SectionComments[typeName(t)]}
	}
	return result, nil
}

func (d *docRegistry[C]) writeSwiftClient(outDir string, out *preparedOutput) error {
	var b strings.Builder
	errorModel := clientErrorModel(d.cfg)
	protobuf := len(d.protobufResponses) != 0

	b.WriteString("// Code generated by apisdkgen. DO NOT EDIT.\n")
	if hasTypedQueries(d.cfg) {
		b.WriteString("import CoreFoundation\n")
	}
	//nolint:dupword // Generated Swift identifiers are not prose.
	b.WriteString(`import Foundation

private struct SSETransportFailure: Swift.Error { let underlying: Swift.Error }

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
        case reading(AsyncThrowingStream<T, Swift.Error>.Iterator)
        case finished
    }
    private let connect: () -> AsyncThrowingStream<T, Swift.Error>
    private var state = State.connecting
    private var backoff = SSEBackoff()
    init(_ connect: @escaping () -> AsyncThrowingStream<T, Swift.Error>) { self.connect = connect }
    func next() async throws -> T? {
        do {
            while true {
                try _Concurrency.Task.checkCancellation()
                var iterator: AsyncThrowingStream<T, Swift.Error>.Iterator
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

public struct ApiError: Swift.Error {
    public let statusCode: Int
`)
	fmt.Fprintf(&b, "    public let code: %s\n", d.swiftErrorCodeType())
	b.WriteString(`    public let message: String
    public let details: [String: JSONValue]?
    /// The response's raw Retry-After header: delay seconds or an HTTP date.
    public let retryAfter: String?
    /// The X-Request-ID that the server echoed or, without one, that the call sent; the server logs the cause under it.
    public let requestId: String?
}

public final class ApiClient {
    private let baseURL: String
    private let tokenProvider: (() -> String?)?
    private let urlSession: URLSession
    // A Date outside a struct, such as a root, is Go apidto.Time seconds.
    private let encoder: JSONEncoder = {
        let e = JSONEncoder()
        e.dateEncodingStrategy = .custom { date, encoder in
            var c = encoder.singleValueContainer()
            try c.encode(date.apiSeconds)
        }
        return e
    }()
    private let decoder: JSONDecoder = {
        let d = JSONDecoder()
        d.dateDecodingStrategy = .custom { decoder in Date(apiSeconds: try decoder.singleValueContainer().decode(Double.self)) }
        return d
    }()
    private let maxSSEEventBytes: Int?
`)
	if protobuf {
		b.WriteString(`    private let preferProtobuf: Bool

    // maxSSEEventBytes optionally bounds named SSE lines and accumulated UTF-8 data; nil accepts any event size.
    public convenience init(baseURL: String, tokenProvider: (() -> String?)? = nil, maxSSEEventBytes: Int? = nil) {
        self.init(baseURL: baseURL, tokenProvider: tokenProvider, maxSSEEventBytes: maxSSEEventBytes, preferProtobuf: false)
    }

    /// Prefer protobuf on routes supporting it, with JSON as a fallback.
    public init(baseURL: String, tokenProvider: (() -> String?)? = nil, maxSSEEventBytes: Int? = nil, preferProtobuf: Bool) {
        self.preferProtobuf = preferProtobuf
`)
	} else {
		b.WriteString(`
    // maxSSEEventBytes optionally bounds named SSE lines and accumulated UTF-8 data; nil accepts any event size.
    public init(baseURL: String, tokenProvider: (() -> String?)? = nil, maxSSEEventBytes: Int? = nil) {
`)
	}
	b.WriteString(`        if let maxSSEEventBytes { precondition(maxSSEEventBytes >= 0) }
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

    private func request<T: Decodable>(_ method: String, path: String, body: Data? = nil, headers: [String: String] = [:]`)
	if protobuf {
		b.WriteString(", protobufResponse: (message: String, decode: (Data) throws -> T)? = nil")
	}
	b.WriteString(`) async throws -> T {
        var req = URLRequest(url: URL(string: baseURL + path)!)
        req.httpMethod = method
`)
	if protobuf {
		b.WriteString(`        let accept = preferProtobuf && protobufResponse != nil ? "application/protobuf, application/json;q=0.9" : "application/json"
        req.setValue(accept, forHTTPHeaderField: "Accept")
`)
	} else {
		b.WriteString(`        req.setValue("application/json", forHTTPHeaderField: "Accept")
`)
	}
	b.WriteString(`        if let body {
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
            req.httpBody = body
        } else if ["POST", "PUT", "PATCH"].contains(method) {
            req.httpBody = Data()
        }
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
`)
	b.WriteString(`        let (data, response) = try await urlSession.data(for: req)
        let httpResponse = response as! HTTPURLResponse
        guard (200..<300).contains(httpResponse.statusCode) else {
            let requestId = httpResponse.value(forHTTPHeaderField: "X-Request-ID") ?? req.value(forHTTPHeaderField: "X-Request-ID")
`)
	fmt.Fprintf(&b, "            if let errResp = try? decoder.decode(%s.self, from: data) {\n", errorModel.TypeName)
	fmt.Fprintf(&b, "                throw ApiError(statusCode: httpResponse.statusCode, code: %s,\n                               message: %s, details: %s,\n                               retryAfter: httpResponse.value(forHTTPHeaderField: \"Retry-After\"), requestId: requestId)\n", errorModel.SwiftCodeExpr, errorModel.SwiftMessageExpr, errorModel.SwiftDetailsExpr)
	b.WriteString(`            }
`)
	fmt.Fprintf(&b, "            throw ApiError(statusCode: httpResponse.statusCode, code: %s,\n", d.swiftUnknownErrorCode("UNKNOWN"))
	b.WriteString(`                           message: String(data: data, encoding: .utf8) ?? "", details: nil,
                           retryAfter: httpResponse.value(forHTTPHeaderField: "Retry-After"), requestId: requestId)
        }
`)
	if protobuf {
		b.WriteString(`        if let protobufResponse,
           httpResponse.value(forHTTPHeaderField: "Content-Type")?.prefix(while: { $0 != ";" }).trimmingCharacters(in: .whitespacesAndNewlines).lowercased() == "application/protobuf" {
            guard httpResponse.value(forHTTPHeaderField: "Protobuf-Message") == protobufResponse.message else {
                throw DecodingError.dataCorrupted(.init(codingPath: [], debugDescription: "Invalid Protobuf-Message header, expected \(protobufResponse.message)"))
            }
            return try protobufResponse.decode(data)
        }
`)
	}
	b.WriteString(`        return try decoder.decode(T.self, from: data)
    }

    private func namedSSEStream<T>(
        path: String, lastEventID: String?, onEventID: ((String) -> Void)?,
        decode: @escaping (String, Data) throws -> T?
    ) -> AsyncThrowingStream<T, Swift.Error> {
        // Decode and callback failures terminate iteration; unknown event types are ignored.
        let reader = SSEFrameReader(open: {
            var req = URLRequest(url: URL(string: self.baseURL + path)!)
            req.setValue("text/event-stream", forHTTPHeaderField: "Accept")
            req.setValue(Self.randomID(), forHTTPHeaderField: "X-Request-ID")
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

    // A decode failure terminates iteration.
    // Framing and pull-based delivery are shared with named streams.
    private func sseStream<T: Decodable>(path: String) -> AsyncThrowingStream<T, Swift.Error> {
        let reader = SSEFrameReader<T>(open: {
            var req = URLRequest(url: URL(string: self.baseURL + path)!)
            req.setValue("text/event-stream", forHTTPHeaderField: "Accept")
            req.setValue(Self.randomID(), forHTTPHeaderField: "X-Request-ID")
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
                    retryAfter: httpResponse.value(forHTTPHeaderField: "Retry-After"),
                    requestId: httpResponse.value(forHTTPHeaderField: "X-Request-ID") ?? req.value(forHTTPHeaderField: "X-Request-ID"))
            }
            return bytes
        }, onEventID: nil, maxSSEEventBytes: nil, decode: { _, data in try self.decoder.decode(T.self, from: data) })
        return AsyncThrowingStream(unfolding: { try await reader.next() })
    }

    private func reconnectingStream<T>(_ connect: @escaping () -> AsyncThrowingStream<T, Swift.Error>) -> AsyncThrowingStream<T, Swift.Error> {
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
	d.writeSwiftProtobufDecoders(&b)

	return out.write(filepath.Join(outDir, "ApiClient.swift"), b.String())
}

func (d *docRegistry[C]) writeSwiftProtobufDecoders(b *strings.Builder) {
	if len(d.protobufResponses) == 0 {
		return
	}
	b.WriteString(swiftProtobufReader)
	if protobufHasField(d.protobufResponses, protobufTimeTypes...) {
		b.WriteString(swiftProtobufTimeParts)
	}
	for i := range d.protobufResponses {
		m := &d.protobufResponses[i]
		fmt.Fprintf(b, "\nprivate extension %s {\n    static func decodeProtobuf(_ data: Data) throws -> Self {\n", typeName(m.Type))
		b.WriteString("        var reader = ProtobufReader(data)\n")
		var cases strings.Builder
		for j := range m.Fields {
			f := &m.Fields[j]
			property := fmt.Sprintf("field%d", f.Number)
			wire := 2
			var read string
			if f.isTime() {
				fmt.Fprintf(b, "        var %s = ProtobufTimeParts()\n", property)
				read = "try reader.mergeTime(into: &" + property + ")"
			} else {
				var typ, zero string
				typ, zero, wire, read = f.swiftProtobufValue(property)
				fmt.Fprintf(b, "        var %s: %s = %s\n", property, typ, zero)
			}
			fmt.Fprintf(&cases, "            case %d:\n                guard wire == %d else { throw reader.invalid(\"Wrong wire type\") }\n", f.Number, wire)
			fmt.Fprintf(&cases, "                %s\n", read)
		}
		b.WriteString("        while !reader.isAtEnd {\n            let (field, wire) = try reader.tag()\n")
		if cases.Len() == 0 {
			b.WriteString("            try reader.skip(field: field, wire: wire)\n")
		} else {
			b.WriteString("            switch field {\n")
			b.WriteString(cases.String())
			b.WriteString("            default:\n                try reader.skip(field: field, wire: wire)\n            }\n")
		}
		b.WriteString("        }\n        return Self(")
		for j := range m.Fields {
			f := &m.Fields[j]
			if j != 0 {
				b.WriteString(", ")
			}
			value := fmt.Sprintf("field%d", f.Number)
			switch f.Type {
			case apidtoTimeType:
				value = "Date(timeIntervalSince1970: Double(try " + value + ".milliseconds(timestamp: true)) / 1000)"
			case apidtoDurationType:
				value = "Double(try " + value + ".milliseconds(timestamp: false)) / 1000"
			}
			fmt.Fprintf(b, "%s: %s", swiftEscapeIdent(swiftPropertyName(f.GoName, f.Name)), value)
		}
		b.WriteString(")\n    }\n}\n")
	}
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
		result[i] = sdkType{Type: t, comment: d.typeFile[typeName(t)]}
	}
	return result, nil
}

// goTypeToTS maps a Go reflect.Type to its TypeScript type string.
func (d *docRegistry[C]) goTypeToTS(t reflect.Type) (string, error) {
	return d.goTypeToTSValue(t, true)
}

// goTypeToTSValue maps a pointer, and a SpecialTypes entry whose mapping admits
// null, to a null union unless a containing field's omission rule suppresses
// null before encoding.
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

	if m := lookupSpecial(d.cfg, t); m != nil {
		// any and unknown already hold null.
		if nullable && admitsNull(m) && !strings.HasSuffix(m.TSType, " | null") && !strings.HasPrefix(m.TSType, "any") && !strings.HasPrefix(m.TSType, "unknown") {
			return m.TSType + " | null", nil
		}
		return m.TSType, nil
	}
	if base64Bytes(t) {
		return "string", nil
	}
	switch t {
	case reflect.TypeFor[map[string]bool]():
		return "{ [key: string]: boolean}", nil
	case reflect.TypeFor[map[string]string]():
		return "{ [key: string]: string}", nil
	}

	if _, ok := d.aliasNames[typeName(t)]; ok {
		return typeName(t), nil
	}

	switch t.Kind() {
	case reflect.String:
		return "string", nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return "number /* " + t.Kind().String() + " */", nil
	case reflect.Bool:
		return "boolean", nil
	case reflect.Slice:
		if isSDKPkg(d.cfg, t.PkgPath()) {
			return typeName(t), nil // Named slice.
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
			return typeName(t), nil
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
		return typeName(t), nil
	default:
		return "", fmt.Errorf("goTypeToTS: unhandled kind %s for %s", t.Kind(), t)
	}
}

// emitTSStruct writes a TypeScript interface to b.
func (d *docRegistry[C]) emitTSStruct(b *strings.Builder, t reflect.Type) error {
	if doc := d.typeDoc[typeName(t)]; doc != "" {
		b.WriteString(formatBlockDoc(doc, ""))
	}
	name := typeName(t)
	fmt.Fprintf(b, "export interface %s {\n", name)
	fields, err := d.schemaFields(t)
	if err != nil {
		return err
	}
	for i := range fields {
		f := &fields[i]
		tsType, err := d.goTypeToTSValue(f.field.Type, f.nullable)
		if err != nil {
			return fmt.Errorf("%s.%s: %w", name, f.name, err)
		}
		b.WriteString(formatBlockDoc(d.fieldDoc[typeName(f.owner)][f.field.Name], "  "))
		key := tsObjectKey(f.name)
		if f.optional {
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
	b.WriteString("// Code generated by apisdkgen. DO NOT EDIT.\n")
	for i := range d.cfg.SpecialTypes {
		special := &d.cfg.SpecialTypes[i]
		if special.TSSource != "" {
			fmt.Fprintf(&b, "import type { %s } from \"./custom.%s.gen\";\nexport type { %s } from \"./custom.%s.gen\";\n", special.TSType, typeName(special.Type), special.TSType, typeName(special.Type))
		}
	}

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
		name := typeName(ns)
		b.WriteString("\n")
		if doc := d.typeDoc[name]; doc != "" {
			b.WriteString(formatBlockDoc(doc, ""))
		}
		if base64Bytes(ns) {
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
		name := typeName(ks.Type)
		b.WriteString("\n")
		if err := d.emitTSStruct(&b, ks.Type); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}

	return out.write(filepath.Join(outDir, "types.gen.ts"), b.String())
}

// tsFieldValueValidator validates a JSON value of t; nullable admits null as
// [docRegistry.goTypeToTSValue] does.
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
	if m := lookupSpecial(d.cfg, t); m != nil {
		if m.TSValidate != "" {
			if nullable && admitsNull(m) {
				return fmt.Sprintf("(%s === null ? null : %s)", pathExpr, fmt.Sprintf(m.TSValidate, pathExpr, pathLit)), nil
			}
			return fmt.Sprintf(m.TSValidate, pathExpr, pathLit), nil
		}
		if m.TSSource != "" {
			return "", fmt.Errorf("response type %s requires TSValidate", t)
		}
	}
	if base64Bytes(t) {
		return fmt.Sprintf("asString(%s, %q)", pathExpr, pathLit), nil
	}
	if t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
		if _, ok := active[t]; ok {
			return "", fmt.Errorf("recursive response container %s is unsupported", t)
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
		return fmt.Sprintf("validate%s(%s)", typeName(t), pathExpr), nil
	}
	expr, err := tsPrimitiveValidator(d.cfg, t, pathExpr, pathLit)
	if err != nil {
		return "", err
	}
	if _, ok := d.aliasNames[typeName(t)]; ok {
		return fmt.Sprintf("(%s as %s)", expr, typeName(t)), nil
	}
	return expr, nil
}

// variantFields returns the JSON names of the payload fields that the kind of
// the discriminated type t requires, or nil when the configuration does not
// name t. When kind has known enum values, they are the optional fields named
// by one; other fields are common metadata. Without enum values, they are all
// the optional fields.
func (d *docRegistry[C]) variantFields(t reflect.Type, fields []schemaField) (map[string]struct{}, error) {
	name := typeName(t)
	if !slices.Contains(d.cfg.Discriminated, name) {
		return nil, nil //nolint:nilnil // Nil marks a type without variants.
	}
	var kinds []string
	for i := range fields {
		if fields[i].name != "kind" {
			continue
		}
		// Read discriminator values from the same enum metadata emitted in the SDK.
		for _, a := range d.aliases {
			if a.name == typeName(fields[i].field.Type) {
				for _, c := range a.constants {
					kinds = append(kinds, c.value)
				}
				break
			}
		}
	}
	variants := map[string]struct{}{}
	for i := range fields {
		f := &fields[i]
		if f.name == "kind" || !f.optional || (len(kinds) != 0 && !slices.Contains(kinds, f.name)) {
			continue
		}
		// A variant payload must survive encoding whenever its kind is set.
		if f.omitEmpty {
			set := f.field.Type
			if set.Kind() == reflect.Pointer {
				set = set.Elem()
			}
			empty, err := d.encodesEmpty(set)
			if err != nil {
				return nil, err
			}
			if empty {
				return nil, fmt.Errorf("%s.%s: omitempty omits the variant payload when it encodes as an empty value; use omitzero", f.owner, f.field.Name)
			}
		}
		variants[f.name] = struct{}{}
	}
	return variants, nil
}

// emitTSDiscriminator writes a discriminated union validator with a kind-based
// dispatch.
func (d *docRegistry[C]) emitTSDiscriminator(b *strings.Builder, t reflect.Type) error {
	name := typeName(t)
	fmt.Fprintf(b, "export function validate%s(raw: ValidatorInput): %s {\n", name, name)
	fmt.Fprintf(b, "  const obj = asObject(raw, %q);\n", name)

	var kindExpr string
	fields, err := d.schemaFields(t)
	if err != nil {
		return err
	}
	variants, err := d.variantFields(t, fields)
	if err != nil {
		return err
	}
	for i := range fields {
		f := &fields[i]
		sf := f.field
		if f.name == "kind" {
			expr := "asString(obj[\"kind\"], \"" + name + ".kind\")"
			if _, ok := d.aliasNames[typeName(sf.Type)]; ok {
				expr = "(" + expr + " as " + typeName(sf.Type) + ")"
			}
			kindExpr = expr
			break
		}
	}
	if kindExpr == "" {
		kindExpr = "asString(obj[\"kind\"], \"" + name + ".kind\")"
	}
	b.WriteString("  if (!Object.prototype.hasOwnProperty.call(obj, \"kind\")) throw new TypeError(\"missing required field: kind\");\n")
	baseFields := []tsFieldBinding{{jsonName: "kind", expr: kindExpr}}
	var variantFields []tsFieldBinding

	for i := range fields {
		f := &fields[i]
		if f.name == "kind" {
			continue
		}
		pathLit := name + "." + f.name
		expr, err := d.tsFieldValueValidator(f.field.Type, fmt.Sprintf("obj[%q]", f.name), pathLit, f.nullable)
		if err != nil {
			return fmt.Errorf("%s.%s: %w", name, f.name, err)
		}
		if _, ok := variants[f.name]; !ok {
			if !f.optional {
				fmt.Fprintf(b, "  if (!Object.prototype.hasOwnProperty.call(obj, %q)) throw new TypeError(%q);\n", f.name, "missing required field: "+pathLit)
			}
			// Common metadata keeps its declared optionality.
			baseFields = append(baseFields, tsFieldBinding{jsonName: f.name, expr: expr, optional: f.optional})
		} else {
			// Variant field: extracted in the switch.
			variantFields = append(variantFields, tsFieldBinding{jsonName: f.name, expr: expr})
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
	name := typeName(t)
	fmt.Fprintf(b, "export function validate%s(raw: ValidatorInput): %s {\n", name, name)
	if special := lookupSpecial(d.cfg, t); special != nil && special.TSSource != "" {
		if special.TSValidate == "" {
			return fmt.Errorf("response type %s requires TSValidate", t)
		}
		fmt.Fprintf(b, "  return %s;\n}\n", fmt.Sprintf(special.TSValidate, "raw", name))
		return nil
	}
	fields, err := d.schemaFields(t)
	if err != nil {
		return err
	}
	if len(fields) == 0 {
		fmt.Fprintf(b, "  asObject(raw, %q);\n  return {};\n}\n", name)
		return nil
	}
	fmt.Fprintf(b, "  const obj = asObject(raw, %q);\n", name)
	var entries strings.Builder
	var required strings.Builder
	for i := range fields {
		f := &fields[i]
		pathLit := name + "." + f.name
		if !f.optional {
			fmt.Fprintf(&required, "  if (!Object.prototype.hasOwnProperty.call(obj, %q)) throw new TypeError(%q);\n", f.name, "missing required field: "+pathLit)
		}
		expr, err := d.tsFieldValueValidator(f.field.Type, fmt.Sprintf("obj[%q]", f.name), pathLit, f.nullable)
		if err != nil {
			return fmt.Errorf("%s.%s: %w", name, f.name, err)
		}
		if f.optional {
			fmt.Fprintf(&entries, "    ...(Object.prototype.hasOwnProperty.call(obj, %q) ? { %s: %s } : {}),\n", f.name, tsObjectKey(f.name), expr)
		} else {
			fmt.Fprintf(&entries, "    %s: %s,\n", tsObjectKey(f.name), expr)
		}
	}

	b.WriteString(required.String())
	b.WriteString("  return {\n")
	b.WriteString(entries.String())
	b.WriteString("  };\n")
	b.WriteString("}\n")
	return nil
}

// generateTSValidate generates TypeScript runtime validators for response DTO structs.
func (d *docRegistry[C]) generateTSValidate(outDir string, out *preparedOutput) error {
	needed, err := d.discoverValidatedStructs()
	if err != nil {
		return err
	}
	// Another payload, such as a named slice or an apidto time type, validates
	// with a function of its own.
	var roots []reflect.Type
	for _, t := range validatedRootTypes(d.cfg) {
		special := lookupSpecial(d.cfg, t)
		if (special != nil && special.TSSource == "" || special == nil && t.Kind() != reflect.Struct) && !slices.Contains(roots, t) {
			roots = append(roots, t)
		}
	}
	if len(needed) == 0 && len(roots) == 0 {
		if slices.ContainsFunc(d.cfg.Routes, func(r apispec.Route) bool { return r.IsSSE }) {
			return errors.New("SSE routes configured without reachable SSE DTO validators")
		}
		return nil
	}

	var b strings.Builder
	b.WriteString("// Code generated by apisdkgen. DO NOT EDIT.\n\n")
	b.WriteString("// Runtime schema validators for JSON responses and SSE payloads.\n")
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
		if _, ok := d.aliasNames[typeName(t)]; ok {
			refTypes[typeName(t)] = struct{}{}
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
	for _, t := range roots {
		if lookupSpecial(d.cfg, t) == nil {
			refTypes[typeName(t)] = struct{}{}
		}
		collectAliases(t)
	}
	for _, ks := range needed {
		refTypes[typeName(ks.Type)] = struct{}{}
		if special := lookupSpecial(d.cfg, ks.Type); special != nil && special.TSSource != "" {
			collectAliases(ks.Type)
			continue
		}
		// Collect alias types used by struct fields (for union type casts).
		fields, err := sdkFields(d.cfg, ks.Type)
		if err != nil {
			return err
		}
		for i := range fields {
			field := &fields[i]
			collectAliases(field.field.Type)
		}
	}
	for i := range d.cfg.SpecialTypes {
		special := &d.cfg.SpecialTypes[i]
		if _, needed := seenTypes[special.Type]; needed && special.TSValidator != "" {
			fmt.Fprintf(&b, "import { %s } from \"./custom.%s.gen\";\n", special.TSValidator, typeName(special.Type))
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

	discriminated := map[string]struct{}{}
	for _, n := range d.cfg.Discriminated {
		discriminated[n] = struct{}{}
	}

	var validators strings.Builder
	for _, ks := range needed {
		name := typeName(ks.Type)
		validators.WriteString("\n")
		_, isDiscriminated := discriminated[name]
		special := lookupSpecial(d.cfg, ks.Type)
		if isDiscriminated && (special == nil || special.TSSource == "") {
			if err := d.emitTSDiscriminator(&validators, ks.Type); err != nil {
				return fmt.Errorf("validate%s: %w", name, err)
			}
			continue
		}
		if err := d.emitTSValidator(&validators, ks.Type); err != nil {
			return fmt.Errorf("validate%s: %w", name, err)
		}
	}
	for _, t := range roots {
		expr, err := d.tsFieldValueValidator(t, "raw", typeName(t), true)
		if err != nil {
			return fmt.Errorf("validate%s: %w", typeName(t), err)
		}
		fmt.Fprintf(&validators, "\nexport function validate%s(raw: ValidatorInput): %s {\n  return %s;\n}\n", typeName(t), d.routeJSONType(t, false, TypeScript), expr)
	}
	var code strings.Builder
	if _, ok := seenTypes[apidtoTimeType]; ok {
		code.WriteString(`
/** Reads Go apidto.Time seconds since the Unix epoch, rounded to the millisecond. */
function asTime(v: ValidatorInput, path: string): Date {
  return new Date(Math.round(asNumber(v, path) * 1000));
}
`)
	}
	code.WriteString(validators.String())
	b.WriteString("// ---- helpers ----\n\n")
	// The client validates the elements of an array response itself.
	uses := code.String()
	if slices.ContainsFunc(d.cfg.Routes, func(r apispec.Route) bool { return r.IsArray }) {
		uses += " validateArray"
	}
	b.WriteString(tsValidateHelpers(uses))
	b.WriteString(code.String())

	return out.write(filepath.Join(outDir, "validate.gen.ts"), b.String())
}

// tsValidateHelpers returns the validate.gen.ts helper declarations that code
// uses, directly or through another helper, so that no unused declaration
// fails a consumer's noUnusedLocals.
func tsValidateHelpers(code string) string {
	type decl struct{ name, src string }
	types := []decl{
		{"ValidatorInput", "type ValidatorInput = unknown;\n"},
		{"ObjectValue", "type ObjectValue = Record<string, ValidatorInput>;\n"},
		{"ValueValidator", "type ValueValidator<T> = (v: ValidatorInput) => T;\n"},
	}
	funcs := []decl{
		{"asObject", `function asObject(v: ValidatorInput, path: string): ObjectValue {
  if (typeof v !== "object" || v === null || Array.isArray(v)) {
    throw new TypeError(path + ": expected object");
  }
  return v as ObjectValue;
}
`},
		{"asString", `function asString(v: ValidatorInput, path: string): string {
  if (typeof v !== "string") {
    throw new TypeError(path + ": expected string, got " + typeof v);
  }
  return v;
}
`},
		{"asNumber", `function asNumber(v: ValidatorInput, path: string): number {
  if (typeof v !== "number" || Number.isNaN(v)) {
    throw new TypeError(path + ": expected number, got " + typeof v);
  }
  return v;
}
`},
		{"asBoolean", `function asBoolean(v: ValidatorInput, path: string): boolean {
  if (typeof v !== "boolean") {
    throw new TypeError(path + ": expected boolean, got " + typeof v);
  }
  return v;
}
`},
		{"validateArray", `export function validateArray<T>(v: ValidatorInput, path: string, elemValidator: ValueValidator<T>): T[] {
  if (!Array.isArray(v)) {
    throw new TypeError(path + ": expected array, got " + (v === null ? "null" : typeof v));
  }
  return v.map((e) => elemValidator(e));
}
`},
		{"validateRecord", `function validateRecord<T>(v: ValidatorInput, path: string, valValidator: ValueValidator<T>): Record<string, T> {
  if (typeof v !== "object" || v === null || Array.isArray(v)) {
    throw new TypeError(path + ": expected object, got " + (v === null ? "null" : Array.isArray(v) ? "array" : typeof v));
  }
  const result: Record<string, T> = {};
  for (const k of Object.keys(v as ObjectValue)) {
    Object.defineProperty(result, k, { value: valValidator((v as ObjectValue)[k]), enumerable: true, writable: true, configurable: true });
  }
  return result;
}
`},
	}
	// A declaration only refers to the ones before it, so one backward pass
	// finds every use.
	used := code
	keep := func(ds []decl) []bool {
		out := make([]bool, len(ds))
		for i := len(ds) - 1; i >= 0; i-- {
			if tsIdentUsed(used, ds[i].name) {
				out[i] = true
				used += ds[i].src
			}
		}
		return out
	}
	keepFuncs := keep(funcs)
	keepTypes := keep(types)
	var b strings.Builder
	for i, d := range types {
		if keepTypes[i] {
			b.WriteString(d.src)
		}
	}
	for i, d := range funcs {
		if keepFuncs[i] {
			b.WriteString("\n")
			b.WriteString(d.src)
		}
	}
	return b.String()
}

// tsIdentUsed reports whether code holds name as a whole identifier.
func tsIdentUsed(code, name string) bool {
	isIdent := func(c byte) bool {
		return c == '_' || c == '$' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
	}
	for i := 0; ; {
		j := strings.Index(code[i:], name)
		if j < 0 {
			return false
		}
		j += i
		end := j + len(name)
		if (j == 0 || !isIdent(code[j-1])) && (end == len(code) || !isIdent(code[end])) {
			return true
		}
		i = j + 1
	}
}

// generateTS generates the TypeScript API client as a createApiClient factory.
func (d *docRegistry[C]) generateTS(outDir string, out *preparedOutput) error {
	errorModel := clientErrorModel(d.cfg)
	hasRequest := len(d.cfg.Routes) > 0
	hasProtobuf := len(d.protobufResponses) != 0
	// Collect all referenced types for the import statement.
	types := map[string]struct{}{}
	validators := map[string]struct{}{}
	protobufRoots := map[reflect.Type]struct{}{}
	// A SpecialTypes entry without source maps to a TypeScript type.
	addType := func(t reflect.Type) {
		if special := lookupSpecial(d.cfg, t); special == nil || special.TSSource != "" {
			types[typeName(t)] = struct{}{}
		}
	}
	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
		if r.Req != nil {
			addType(r.Req)
		}
		if r.Query != nil {
			types[r.Query.Name()] = struct{}{}
		}
		addType(r.Resp)
		validators["validate"+routeRespName(r)] = struct{}{}
		if r.IsArray {
			validators["validateArray"] = struct{}{}
		}
		if r.ProtobufResponse {
			protobufRoots[r.Resp] = struct{}{}
		}
		if r.IsSSE {
			for j := range r.SSEEvents {
				e := &r.SSEEvents[j]
				if e.Resp != nil {
					addType(e.Resp)
					validators["validate"+e.Resp.Name()] = struct{}{}
				}
			}
		}
	}
	for i := range d.protobufResponses {
		addType(d.protobufResponses[i].Type)
	}
	if hasRequest {
		types[errorModel.TypeName] = struct{}{}
	}
	if name := d.errorCodeTypeName(); name != "" {
		types[name] = struct{}{}
	}

	sorted := slices.Sorted(maps.Keys(types))

	// The validators convert the times of a response; request bodies encode them.
	encodesTime := false
	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
		if r.IsSSE {
			continue
		}
		if r.Req != nil && !encodesTime {
			var err error
			if encodesTime, err = d.reachesTime(r.Req); err != nil {
				return err
			}
		}
	}

	var b strings.Builder
	b.WriteString("// Code generated by apisdkgen. DO NOT EDIT.\n")
	if len(sorted) > 0 {
		fmt.Fprintf(&b, "import type { %s } from \"./types.gen\";\n", strings.Join(sorted, ", "))
	}
	if len(validators) > 0 {
		sortedVal := slices.Sorted(maps.Keys(validators))
		fmt.Fprintf(&b, "import { %s } from \"./validate.gen\";\n", strings.Join(sortedVal, ", "))
	}
	b.WriteString("\n")
	if hasProtobuf {
		w := &tsProtobufWriter{b: &b}
		if err := w.write(d.protobufResponses, protobufRoots); err != nil {
			return err
		}
	}
	if encodesTime {
		b.WriteString(`/** Writes each Date as Go apidto.Time seconds since the Unix epoch. */
function encodeTime(this: unknown, key: string, value: unknown): unknown {
  const raw = (this as Record<string, unknown>)[key];
  return raw instanceof Date ? raw.getTime() / 1000 : value;
}

`)
	}

	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
		w := &routeWriter{r: r, b: &b, params: extractPathParams(r.Path)}
		w.writeTSSSEHandlers(d.rootType(TypeScript))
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
    /** The X-Request-ID that the server echoed or, without one, that the call sent; the server logs the cause under it. */
    public requestId: string | null = null,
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
		accept := "\"application/json\""
		b.WriteString("function makeRequester(fetchFn: FetchFn")
		if hasProtobuf {
			b.WriteString(", preferProtobuf: boolean")
			accept = "preferProtobuf && protobufResponse ? \"application/protobuf, application/json;q=0.9\" : " + accept
		}
		b.WriteString(`) {
  return async function request<T>(method: string, path: string, body: unknown, headers: Record<string, string> | undefined, callerSignal: AbortSignal | undefined, validate: (v: unknown) => T`)
		if hasProtobuf {
			b.WriteString(", protobufResponse?: { message: string; decode: (data: globalThis.Uint8Array) => T }")
		}
		b.WriteString(`): Promise<T> {
    const deadline = AbortSignal.timeout(60_000);
    const signal = callerSignal ? AbortSignal.any([callerSignal, deadline]) : deadline;
    signal.throwIfAborted();
    // A new X-Request-ID for each call and, on a write, a new Idempotency-Key, which a retry
    // resending this request keeps, so the server can recognize a repeated write.
    const requestHeaders: Record<string, string> = { Accept: ` + accept + `, "X-Request-ID": randomID() };
    if (method !== "GET" && method !== "HEAD") requestHeaders["Idempotency-Key"] = ` + "`\"${randomID()}\"`" + `;
    const init: RequestInit = { method, signal };
`)
		if encodesTime {
			b.WriteString("    const jsonBody = JSON.stringify(body, encodeTime);\n")
		} else {
			b.WriteString("    const jsonBody = JSON.stringify(body);\n")
		}
		b.WriteString(`    if (jsonBody !== undefined) {
      requestHeaders["Content-Type"] = "application/json";
      init.body = jsonBody;
    }
    const byName = new globalThis.Map<string, [string, string]>();
    for (const [name, value] of [...Object.entries(requestHeaders), ...Object.entries(headers ?? {})]) {
      byName.set(name.toLowerCase(), [name, value]);
    }
    init.headers = Object.fromEntries(byName.values());
    const res = await fetchFn(path, init);
    if (!res.ok) {
      // A body that is not the error model, such as a proxy's plain-text 429, keeps its status.
      const retryAfter = res.headers.get("Retry-After");
      const requestId = res.headers.get("X-Request-ID") ?? new globalThis.Headers(init.headers).get("X-Request-ID");
      const text = await res.text();
      let e: APIError;
      try {
`)
		fmt.Fprintf(&b, "        const err = JSON.parse(text) as %s;\n", errorModel.TypeName)
		fmt.Fprintf(&b, "        e = new APIError(res.status, %s, %s, retryAfter, requestId);\n", errorModel.TSCodeExpr, errorModel.TSDetailsExpr)
		fmt.Fprintf(&b, "        e.message = %s;\n", errorModel.TSMessageExpr)
		b.WriteString(`      } catch {
`)
		fmt.Fprintf(&b, "        e = new APIError(res.status, %s, undefined, retryAfter, requestId);\n", d.tsUnknownErrorCode("UNKNOWN"))
		b.WriteString(`        e.message = text;
      }
      throw e;
    }
`)
		if hasProtobuf {
			b.WriteString(`    if (protobufResponse && res.headers.get("Content-Type")?.split(";", 1)[0]?.trim().toLowerCase() === "application/protobuf") {
      const { message, decode } = protobufResponse;
      if (res.headers.get("Protobuf-Message") !== message) {
        void res.body?.cancel().catch(() => {});
        throw new globalThis.Error("Invalid Protobuf-Message header, expected " + message);
      }
      const reader = res.body?.getReader();
      if (!reader) return decode(new globalThis.Uint8Array());
      let data = new globalThis.Uint8Array();
      let size = 0;
      try {
        for (;;) {
          const { done, value } = await reader.read();
          if (done) break;
          const end = size + value.length;
          if (end > data.length) {
            const capacity = globalThis.Math.max(end, data.length * 2);
            const next = new globalThis.Uint8Array(capacity);
            next.set(data);
            data = next;
          }
          data.set(value, size);
          size = end;
        }
      } finally {
        reader.releaseLock();
      }
      return decode(data.subarray(0, size));
    }
`)
		}
		b.WriteString(`    return validate(await res.json());
  };
}

`)
	}

	// createApiClient factory function wrapping all methods.
	b.WriteString("// createApiClient returns an API client bound to the given fetch function.\n")
	b.WriteString("// When fetchFn is omitted, globalThis.fetch is used.\n")
	switch {
	case hasProtobuf:
		b.WriteString("export function createApiClient(fetchFn?: FetchFn, options?: { preferProtobuf?: boolean }) {\n")
		b.WriteString("  const request = makeRequester(fetchFn ?? globalThis.fetch.bind(globalThis), options?.preferProtobuf === true);\n")
	case hasRequest:
		b.WriteString("// eslint-disable-next-line @typescript-eslint/no-explicit-any\n")
		b.WriteString("export function createApiClient(fetchFn: FetchFn = (globalThis as any).fetch.bind(globalThis)) {\n")
		b.WriteString("  const request = makeRequester(fetchFn);\n")
	default:
		b.WriteString("// eslint-disable-next-line @typescript-eslint/no-explicit-any\n")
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

// reachesTime reports whether a JSON value of t may hold an apidto.Time.
func (d *docRegistry[C]) reachesTime(t reflect.Type) (bool, error) {
	seen := map[reflect.Type]struct{}{}
	var walk func(reflect.Type) (bool, error)
	walk = func(t reflect.Type) (bool, error) {
		if t == apidtoTimeType {
			return true, nil
		}
		if _, ok := seen[t]; ok || lookupSpecial(d.cfg, t) != nil || base64Bytes(t) {
			return false, nil
		}
		seen[t] = struct{}{}
		switch t.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
			return walk(t.Elem())
		case reflect.Struct:
			if !isSDKPkg(d.cfg, t.PkgPath()) {
				return false, nil
			}
			fields, err := d.schemaFields(t)
			if err != nil {
				return false, err
			}
			for i := range fields {
				f := &fields[i]
				if ok, err := walk(f.field.Type); err != nil || ok {
					return ok, err
				}
			}
		default:
			// Other scalars hold no value.
		}
		return false, nil
	}
	return walk(t)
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

	// Special cases.
	if m := lookupSpecial(d.cfg, t); m != nil {
		return m.KTType, nil
	}
	if base64Bytes(t) {
		return "ByteArray", nil
	}

	// Named string aliases (Harness, EventKind).
	if _, ok := d.aliasNames[typeName(t)]; ok {
		return typeName(t), nil
	}

	switch t.Kind() {
	case reflect.String:
		return "String", nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Uint8, reflect.Uint16:
		return "Int", nil
	case reflect.Int64, reflect.Uint, reflect.Uint32, reflect.Uint64:
		return "Long", nil // JSON numbers; unsigned semantics not enforced at wire level.
	case reflect.Float32:
		return "Float", nil
	case reflect.Float64:
		return "Double", nil
	case reflect.Bool:
		return "Boolean", nil
	case reflect.Slice:
		if isSDKPkg(d.cfg, t.PkgPath()) {
			return typeName(t), nil // Named slice.
		}
		e, err := d.goTypeToKotlinValue(t.Elem(), true)
		if err != nil {
			return "", err
		}
		return "List<" + e + ">", nil
	case reflect.Map:
		if isSDKPkg(d.cfg, t.PkgPath()) {
			return typeName(t), nil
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
		return typeName(t), nil
	default:
		return "", fmt.Errorf("goTypeToKotlin: unhandled kind %s for %s", t.Kind(), t)
	}
}

// parseStructFields extracts kotlinField entries from a reflect.Type. For the
// query variant, a field that a query string may leave out is optional.
func (d *docRegistry[C]) parseStructFields(t reflect.Type, query bool) (kotlinFields, error) {
	selected, err := d.schemaFields(t)
	if err != nil {
		return nil, err
	}
	fields := make(kotlinFields, 0, len(selected))
	names := make(map[string]struct{}, len(selected))
	for i := range selected {
		f := &selected[i]
		sf := f.field
		jsonName := f.name
		ktType, err := d.goTypeToKotlin(sf.Type)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", typeName(t), jsonName, err)
		}
		optional, presence := f.optional, f.optional && f.nullable
		if query {
			optional, presence = f.queryOptional(), false
		}
		nullable := optional || f.nullable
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

		fields = append(fields, kotlinField{
			jsonName:   jsonName,
			ktName:     ktName,
			ktType:     ktType,
			nullable:   nullable,
			optional:   optional,
			presence:   presence,
			serialName: sn,
			doc:        d.fieldDoc[typeName(f.owner)][sf.Name],
		})
	}
	return fields, nil
}

// emitKotlinStruct writes a @Serializable Kotlin DTO class to b.
func (d *docRegistry[C]) emitKotlinStruct(b *strings.Builder, t reflect.Type) error {
	return d.emitKotlinStructVariant(b, t, false)
}

func (d *docRegistry[C]) emitKotlinStructVariant(b *strings.Builder, t reflect.Type, query bool) error {
	if doc := d.typeDoc[typeName(t)]; doc != "" {
		b.WriteString(formatBlockDoc(doc, ""))
	}
	fields, err := d.parseStructFields(t, query)
	if err != nil {
		return err
	}
	name := typeName(t)
	var check string
	if query {
		name += "Query"
	} else if check, err = d.kotlinVariantCheck(t, fields); err != nil {
		return err
	}

	if len(fields) == 0 {
		b.WriteString("@Serializable\n")
		fmt.Fprintf(b, "class %s\n", name)
		return nil
	}

	// Compact single-line form for structs with ≤2 fields and no field metadata.
	if len(fields) <= 2 && !fields.needBlock() && check == "" {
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
			fmt.Fprintf(b, "@SerialName(%s) ", nativeStringLiteral(f.serialName, Kotlin))
		}
		f.writeDecl(b)
		b.WriteString(",\n")
	}
	b.WriteString(")" + check + "\n")
	return nil
}

// kotlinVariantCheck returns the class body that rejects a discriminated value
// whose kind lacks its payload, or "" without variants. Deserialization runs
// the initializer, as does the constructor.
func (d *docRegistry[C]) kotlinVariantCheck(t reflect.Type, fields kotlinFields) (string, error) {
	selected, err := d.schemaFields(t)
	if err != nil {
		return "", err
	}
	variants, err := d.variantFields(t, selected)
	if err != nil || len(variants) == 0 {
		return "", err
	}
	kind := ""
	var cases strings.Builder
	for i := range fields {
		f := &fields[i]
		if f.jsonName == "kind" {
			kind = "this." + f.ktName
			if f.ktType != "String" {
				kind += ".value"
			}
		}
		if _, ok := variants[f.jsonName]; !ok {
			continue
		}
		missing := "null"
		if f.presence {
			missing = "JSONPresence.Missing"
		}
		fmt.Fprintf(&cases, "            %s -> this.%s == %s\n", nativeStringLiteral(f.jsonName, Kotlin), f.ktName, missing)
	}
	if kind == "" {
		return "", fmt.Errorf("discriminated type %s has no kind field", typeName(t))
	}
	return " {\n    init {\n        val missing = when (" + kind + ") {\n" + cases.String() +
		"            else -> false // Unknown kinds pass through.\n        }\n" +
		"        if (missing) throw kotlinx.serialization.SerializationException(\"missing required field: " + typeName(t) + ".${" + kind + "}\")\n    }\n}", nil
}

func (d *docRegistry[C]) writeKotlinTypes(outDir string, out *preparedOutput) error {
	var b strings.Builder
	b.WriteString("// Code generated by apisdkgen. DO NOT EDIT.\n")
	b.WriteString("@file:UseSerializers(InstantSerializer::class, DurationSerializer::class, ByteStringSerializer::class)\n@file:OptIn(kotlinx.serialization.ExperimentalSerializationApi::class)\n\n")
	fmt.Fprintf(&b, "package %s\n\n", d.cfg.KotlinPackage)
	b.WriteString("import kotlin.time.Duration\n")
	b.WriteString("import kotlin.time.Duration.Companion.milliseconds\n")
	b.WriteString("import kotlin.time.Instant\n")
	b.WriteString("import kotlinx.serialization.KSerializer\n")
	b.WriteString("import kotlinx.serialization.SerialName\n")
	b.WriteString("import kotlinx.serialization.Serializable\n")
	b.WriteString("import kotlinx.serialization.UseSerializers\n")
	b.WriteString("import kotlinx.serialization.descriptors.PrimitiveKind\n")
	b.WriteString("import kotlinx.serialization.descriptors.PrimitiveSerialDescriptor\n")
	b.WriteString("import kotlinx.serialization.encoding.Decoder\n")
	b.WriteString("import kotlinx.serialization.encoding.Encoder\n")
	b.WriteString("import kotlinx.serialization.json.JsonDecoder\n")
	b.WriteString("import kotlinx.serialization.json.JsonElement\n")
	b.WriteString("import kotlinx.serialization.json.JsonEncoder\n")
	b.WriteString("import kotlinx.serialization.json.JsonNull\n")
	b.WriteString("import kotlinx.serialization.json.JsonUnquotedLiteral\n")
	b.WriteString("import kotlinx.serialization.json.jsonPrimitive\n\n")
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
	b.WriteString(`/** Encodes Go apidto.Time as seconds since the Unix epoch, rounded half away from zero to the millisecond. */
object InstantSerializer : KSerializer<Instant> {
    override val descriptor = PrimitiveSerialDescriptor("apidto.Time", PrimitiveKind.DOUBLE)
    override fun serialize(encoder: Encoder, value: Instant) {
        // nanosecondsOfSecond is never negative, so ms is the floor.
        val ms = value.epochSeconds * 1000 + value.nanosecondsOfSecond / 1_000_000
        val rest = value.nanosecondsOfSecond % 1_000_000
        // A tie rounds up only above zero.
        val up = if (ms < 0) rest > 500_000 else rest >= 500_000
        encodeMillis(encoder, if (up) ms + 1 else ms)
    }
    override fun deserialize(decoder: Decoder): Instant = Instant.fromEpochMilliseconds(decodeMillis(decoder))
}

/** Encodes Go apidto.Duration as seconds, rounded half away from zero to the millisecond. */
object DurationSerializer : KSerializer<Duration> {
    override val descriptor = PrimitiveSerialDescriptor("apidto.Duration", PrimitiveKind.DOUBLE)
    override fun serialize(encoder: Encoder, value: Duration) {
        // Beyond the Long range of nanoseconds, a Duration holds whole milliseconds.
        val ns = value.inWholeNanoseconds
        if (ns == Long.MAX_VALUE || ns == Long.MIN_VALUE) return encodeMillis(encoder, value.inWholeMilliseconds)
        val rest = ns % 1_000_000
        encodeMillis(encoder, ns / 1_000_000 + if (rest >= 500_000) 1 else if (rest <= -500_000) -1 else 0)
    }
    override fun deserialize(decoder: Decoder): Duration = decodeMillis(decoder).milliseconds
}

/** Writes ms as the shortest decimal number of seconds, as Go apidto does. */
private fun encodeMillis(encoder: Encoder, ms: Long) {
    if (encoder is JsonEncoder) encoder.encodeJsonElement(JsonUnquotedLiteral(java.math.BigDecimal.valueOf(ms, 3).stripTrailingZeros().toPlainString()))
    else encoder.encodeDouble(ms / 1000.0)
}

/** Reads exact seconds as milliseconds, rounded half away from zero, and null as zero, as Go apidto does. */
private fun decodeMillis(decoder: Decoder): Long {
    val text = if (decoder is JsonDecoder) {
        val v = decoder.decodeJsonElement().jsonPrimitive
        if (v.isString) throw kotlinx.serialization.SerializationException("want a number of seconds, got a string")
        if (v is JsonNull) "0" else v.content
    } else decoder.decodeDouble().toString()
    return java.math.BigDecimal(text).movePointRight(3).setScale(0, java.math.RoundingMode.HALF_UP).longValueExact()
}
`)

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
			fmt.Fprintf(&b, "        override val value = %s\n", nativeStringLiteral(c.value, Kotlin))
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
			fmt.Fprintf(&b, "            %s -> %s.%s\n", nativeStringLiteral(c.value, Kotlin), a.name, a.shortName(c))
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
		if base64Bytes(ns) {
			fmt.Fprintf(&b, "\ntypealias %s = ByteArray\n", typeName(ns))
			continue
		}
		ktElem, err := d.goTypeToKotlinValue(ns.Elem(), true)
		if err != nil {
			return fmt.Errorf("%s: %w", typeName(ns), err)
		}
		if ns.Kind() == reflect.Map {
			key, err := d.goTypeToKotlin(ns.Key())
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "\ntypealias %s = Map<%s, %s>\n", typeName(ns), key, ktElem)
		} else {
			fmt.Fprintf(&b, "\ntypealias %s = List<%s>\n", typeName(ns), ktElem)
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
	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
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
	b.WriteString("<!-- Code generated by apisdkgen. DO NOT EDIT. -->\n\n")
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
				req = "`" + strings.ReplaceAll(d.routeJSONType(r.Req, false, TypeScript), "|", "\\|") + "`"
			}
			if r.Query != nil {
				if req != "" {
					req += "<br>"
				}
				req += "Query: `" + r.Query.Name() + "Query`"
			}
			resp := "`" + strings.ReplaceAll(d.routeJSONType(r.Resp, r.IsArray, TypeScript), "|", "\\|") + "`"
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
	for j := range d.cfg.Routes {
		r := &d.cfg.Routes[j]
		if r.Query == nil {
			continue
		}
		if _, ok := seenQueries[r.Query]; ok {
			continue
		}
		seenQueries[r.Query] = struct{}{}
		fields, err := routeQueryFields(d.cfg, r)
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "\n### %sQuery parameters\n\n| Parameter | Type | Required |\n|-----------|------|----------|\n", r.Query.Name())
		for i := range fields {
			f := &fields[i]
			typ, err := goTypeToDocValue(d.cfg, f.field.Type, false)
			if err != nil {
				return err
			}
			typ = strings.TrimSuffix(typ, " | null")
			required := ""
			if !f.optional {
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
	seeds := routeSeedTypes(d.cfg, true)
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
			if base64Bytes(t) {
				fmt.Fprintf(&b, "\n### %s\n\n`type %s = base64 string`\n", typeName(t), typeName(t))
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
			fmt.Fprintf(&b, "\n### %s\n\n`type %s = %s`\n", typeName(t), typeName(t), typ)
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
	fmt.Fprintf(b, "\n### %s\n\n", typeName(t))
	if typeDoc := d.typeDoc[typeName(t)]; typeDoc != "" {
		fmt.Fprintf(b, "%s\n\n", typeDoc)
	}
	b.WriteString("| Field | Type | Description | Required |\n")
	b.WriteString("|-------|------|-------------|----------|\n")
	fields, err := d.schemaFields(t)
	if err != nil {
		return err
	}
	for i := range fields {
		f := &fields[i]
		sf := f.field
		jsonName := f.name
		docType, err := goTypeToDocValue(d.cfg, sf.Type, f.nullable)
		if err != nil {
			return fmt.Errorf("%s.%s: %w", typeName(t), jsonName, err)
		}
		req := "yes"
		if f.optional {
			req = ""
		}
		fieldDoc := markdownCell(d.fieldDoc[typeName(f.owner)][sf.Name])
		if name := sf.Tag.Get("query"); name != "" && name != "-" {
			if fieldDoc != "" {
				fieldDoc += "<br>"
			}
			fieldDoc += "Query parameter: `" + name + "`."
		}
		fmt.Fprintf(b, "| `%s` | `%s` | %s | %s |\n", jsonName, strings.ReplaceAll(docType, "|", "\\|"), fieldDoc, req)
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
	if m := lookupSpecial(d.cfg, t); m != nil {
		return m.SwiftType, nil
	}
	if base64Bytes(t) {
		return "Data", nil
	}

	if _, ok := d.aliasNames[typeName(t)]; ok {
		return typeName(t), nil
	}
	switch t.Kind() {
	case reflect.String:
		return "String", nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "Int", nil
	case reflect.Float32:
		return "Float", nil
	case reflect.Float64:
		return "Double", nil
	case reflect.Bool:
		return "Bool", nil
	case reflect.Slice:
		if isSDKPkg(d.cfg, t.PkgPath()) {
			return typeName(t), nil // Named slice.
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
			return typeName(t), nil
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
		return typeName(t), nil
	default:
		return "", fmt.Errorf("goTypeToSwift: unhandled kind %s for %s", t.Kind(), t)
	}
}

// emitSwiftStruct writes a public Codable struct to b.
func (d *docRegistry[C]) emitSwiftStruct(b *strings.Builder, t reflect.Type) error {
	return d.emitSwiftStructVariant(b, t, false)
}

func (d *docRegistry[C]) emitSwiftStructVariant(b *strings.Builder, t reflect.Type, query bool) error {
	if doc := d.typeDoc[typeName(t)]; doc != "" {
		b.WriteString(formatSwiftDoc(doc, ""))
	}
	name := typeName(t)
	if query {
		name += "Query"
	}
	fmt.Fprintf(b, "public struct %s: Codable {\n", name)
	var swiftFields []swiftField
	// A required nullable, a presence, a Date, or a variant property needs coding methods.
	customCoding := false
	var codingKeys []string
	needCodingKeys := false
	fields, err := d.schemaFields(t)
	if err != nil {
		return err
	}
	var variants map[string]struct{}
	if !query {
		if variants, err = d.variantFields(t, fields); err != nil {
			return err
		}
		// Decoding also checks that the kind has its payload.
		customCoding = len(variants) != 0
	}
	kind := ""
	var variantCases strings.Builder
	names := make(map[string]struct{}, len(fields))
	for i := range fields {
		f := &fields[i]
		sf := f.field
		jsonName := f.name
		swiftType, err := d.goTypeToSwift(sf.Type)
		if err != nil {
			return fmt.Errorf("%s.%s: %w", name, jsonName, err)
		}
		optional := f.optional
		if query {
			optional = f.queryOptional()
		}
		nullable := f.nullable
		if base, ok := strings.CutSuffix(swiftType, "?"); ok {
			swiftType = base
			nullable = true
		}
		presence := !query && f.optional && f.nullable
		if !query && (presence || (nullable && !optional)) {
			customCoding = true
		}
		base := sf.Type
		for base.Kind() == reflect.Pointer {
			base = base.Elem()
		}
		wire := d.swiftTimeWire(base)
		if wire != nil {
			customCoding = true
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
		if jsonName == "kind" {
			kind = "self." + swiftName
			if swiftType != "String" {
				kind += ".value"
			}
		}
		if _, ok := variants[jsonName]; ok {
			missing := "self." + swiftName + " == nil"
			if presence {
				missing = "case .missing = self." + swiftName
			}
			fmt.Fprintf(&variantCases, "        case %s: if %s { throw DecodingError.keyNotFound(Self.CodingKeys.%s, .init(codingPath: c.codingPath, debugDescription: %s)) }\n", nativeStringLiteral(jsonName, Swift), missing, swiftName, nativeStringLiteral("missing required field: "+name+"."+jsonName, Swift))
		}
		if rawSwiftName == jsonName {
			codingKeys = append(codingKeys, fmt.Sprintf("        case %s\n", swiftEscapeIdent(rawSwiftName)))
		} else {
			needCodingKeys = true
			codingKeys = append(codingKeys, fmt.Sprintf("        case %s = %s\n", swiftEscapeIdent(rawSwiftName), nativeStringLiteral(jsonName, Swift)))
		}

		if fdocs, ok := d.fieldDoc[typeName(f.owner)]; ok {
			if fdoc := fdocs[sf.Name]; fdoc != "" {
				b.WriteString(formatSwiftDoc(fdoc, "    "))
			}
		}
		swiftFields = append(swiftFields, swiftField{swiftName, swiftType, optional, nullable, presence, wire})
		switch {
		case presence:
			fmt.Fprintf(b, "    public let %s: JSONPresence<%s>\n", swiftName, swiftType)
		case optional || nullable:
			fmt.Fprintf(b, "    public let %s: %s?\n", swiftName, swiftType)
		default:
			fmt.Fprintf(b, "    public let %s: %s\n", swiftName, swiftType)
		}
	}
	if len(variants) != 0 && kind == "" {
		return fmt.Errorf("discriminated type %s has no kind field", name)
	}
	if needCodingKeys || customCoding {
		b.WriteString("\n    private enum CodingKeys: String, CodingKey {\n")
		for _, key := range codingKeys {
			b.WriteString(key)
		}
		b.WriteString("    }\n")
	}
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
	if customCoding {
		b.WriteString("\n    public init(from decoder: Decoder) throws {\n        let c = try decoder.container(keyedBy: Self.CodingKeys.self)\n")
		for _, f := range swiftFields {
			if w := f.wire; w != nil {
				switch {
				case f.presence:
					fmt.Fprintf(b, "        if !c.contains(.%s) { self.%s = .missing } else if try c.decodeNil(forKey: .%s) { self.%s = .null } else { self.%s = .value(%s) }\n", f.name, f.name, f.name, f.name, f.name, w.decode(fmt.Sprintf("try c.decode(%s.self, forKey: .%s)", w.typ, f.name)))
				case f.optional:
					fmt.Fprintf(b, "        self.%s = try c.decodeIfPresent(%s.self, forKey: .%s).map { %s }\n", f.name, w.typ, f.name, w.decode("$0"))
				case f.nullable:
					fmt.Fprintf(b, "        self.%s = try c.decode(%s?.self, forKey: .%s).map { %s }\n", f.name, w.typ, f.name, w.decode("$0"))
				default:
					fmt.Fprintf(b, "        self.%s = %s\n", f.name, w.decode(fmt.Sprintf("try c.decode(%s.self, forKey: .%s)", w.typ, f.name)))
				}
				continue
			}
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
		if len(variants) != 0 {
			fmt.Fprintf(b, "        switch %s {\n%s        default: break // Unknown kinds pass through.\n        }\n", kind, variantCases.String())
		}
		b.WriteString("    }\n\n    public func encode(to encoder: Encoder) throws {\n        var c = encoder.container(keyedBy: Self.CodingKeys.self)\n")
		for _, f := range swiftFields {
			value := "value"
			if f.wire != nil {
				value = f.wire.encode(value)
			}
			if f.presence {
				fmt.Fprintf(b, "        switch self.%s { case .missing: break; case .null: try c.encodeNil(forKey: .%s); case .value(let value): try c.encode(%s, forKey: .%s) }\n", f.name, f.name, value, f.name)
				continue
			}
			method := "encode"
			if f.optional {
				method = "encodeIfPresent"
			}
			value = "self." + f.name
			if f.wire != nil && (f.optional || f.nullable) {
				value += ".map { " + f.wire.encode("$0") + " }"
			} else if f.wire != nil {
				value = f.wire.encode(value)
			}
			fmt.Fprintf(b, "        try c.%s(%s, forKey: .%s)\n", method, value, f.name)
		}
		b.WriteString("    }\n")
	}
	b.WriteString("}\n")
	return nil
}

// swiftTimeWire returns how a Swift value of t converts each Date, or nil when
// it holds none outside a struct, whose own coding methods convert it.
func (d *docRegistry[C]) swiftTimeWire(t reflect.Type) *swiftWire {
	if t == apidtoTimeType {
		return &swiftWire{
			typ:    "Double",
			decode: func(x string) string { return "Date(apiSeconds: " + x + ")" },
			encode: func(x string) string { return x + ".apiSeconds" },
		}
	}
	if lookupSpecial(d.cfg, t) != nil || base64Bytes(t) {
		return nil
	}
	switch t.Kind() {
	case reflect.Pointer:
		// Swift collapses nested optionals into one.
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		w := d.swiftTimeWire(t)
		if w == nil {
			return nil
		}
		return &swiftWire{
			typ:    w.typ + "?",
			decode: func(x string) string { return x + ".map { " + w.decode("$0") + " }" },
			encode: func(x string) string { return x + ".map { " + w.encode("$0") + " }" },
		}
	case reflect.Slice, reflect.Map:
		w := d.swiftTimeWire(t.Elem())
		if w == nil {
			return nil
		}
		if t.Kind() == reflect.Slice {
			return &swiftWire{
				typ:    "[" + w.typ + "]",
				decode: func(x string) string { return x + ".map { " + w.decode("$0") + " }" },
				encode: func(x string) string { return x + ".map { " + w.encode("$0") + " }" },
			}
		}
		return &swiftWire{
			typ:    "[String: " + w.typ + "]",
			decode: func(x string) string { return x + ".mapValues { " + w.decode("$0") + " }" },
			encode: func(x string) string { return x + ".mapValues { " + w.encode("$0") + " }" },
		}
	default:
		return nil
	}
}

func (d *docRegistry[C]) writeSwiftTypes(outDir string, out *preparedOutput) error {
	var b strings.Builder
	b.WriteString("// Code generated by apisdkgen. DO NOT EDIT.\nimport Foundation\n\n")
	b.WriteString(`// Go apidto.Time is seconds since the Unix epoch, rounded to the millisecond,
// whatever the date strategy of the JSONDecoder or JSONEncoder.
extension Date {
    init(apiSeconds: Double) { self.init(timeIntervalSince1970: (apiSeconds * 1000).rounded() / 1000) }
    var apiSeconds: Double { (timeIntervalSince1970 * 1000).rounded() / 1000 }
}

`)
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
			fmt.Fprintf(&b, "    public static let %s = %s(%s)\n", a.shortName(c), a.name, nativeStringLiteral(c.value, Swift))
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
		if doc := d.typeDoc[typeName(ns)]; doc != "" {
			b.WriteString(formatSwiftDoc(doc, ""))
		}
		if base64Bytes(ns) {
			fmt.Fprintf(&b, "public typealias %s = Data\n", typeName(ns))
			continue
		}
		swElem, err := d.goTypeToSwiftValue(ns.Elem(), true)
		if err != nil {
			return fmt.Errorf("%s: %w", typeName(ns), err)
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
			fmt.Fprintf(&b, "public typealias %s = [%s: %s]\n", typeName(ns), key, swElem)
		} else {
			fmt.Fprintf(&b, "public typealias %s = [%s]\n", typeName(ns), swElem)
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
	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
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
		case t.Kind() == reflect.Slice && d.storage != apispec.TOML && base64Bytes(t):
			s = &jsonSchema{Type: "string", ContentEncoding: "base64"}
		case t.Kind() == reflect.Slice:
			items, err := d.schema(t.Elem(), true)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", typeName(t), err)
			}
			s = &jsonSchema{Type: "array", Items: items}
		case t.Kind() == reflect.Map:
			var err error
			if s, err = d.mapSchema(t); err != nil {
				return nil, fmt.Errorf("%s: %w", typeName(t), err)
			}
		case t.Kind() == reflect.Struct:
			var err error
			if s, err = d.structSchema(t); err != nil {
				return nil, err
			}
		case t.Kind() == reflect.String:
			if _, ok := schemas[typeName(t)]; ok {
				continue
			}
			s = &jsonSchema{Type: "string"}
		default:
			// Other named scalars are described inline by their kind.
			continue
		}
		if s.Description == "" {
			s.Description = d.typeDoc[typeName(t)]
		}
		schemas[typeName(t)] = s
	}
	return schemas, nil
}

// schema maps a Go type to a fresh schema following goTypeToDocValue:
// nullable admits null for a pointer and a SpecialTypes entry whose mapping
// admits null. In a JSON storage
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
	if t == apidtoTimeType || t == apidtoDurationType {
		s := &jsonSchema{Type: "number", Description: "Seconds, with millisecond precision."}
		if t == apidtoTimeType {
			s.Description = "Seconds since the Unix epoch, with millisecond precision."
		}
		// The method of an apidto time type reads JSON null as zero; TOML has no
		// null.
		if d.storage == apispec.JSON {
			s = s.orNull()
		}
		return s, nil
	}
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
	if m := lookupSpecial(d.cfg, t); m != nil {
		s := &jsonSchema{Description: m.DocType}
		if m.JSONSchema != "" {
			s = &jsonSchema{raw: jsontext.Value(m.JSONSchema)}
		}
		if nullable && admitsNull(m) {
			s = s.orNull()
		}
		return s, nil
	}
	if t.Name() != "" && isSDKPkg(d.cfg, t.PkgPath()) {
		switch t.Kind() {
		case reflect.Slice, reflect.Map, reflect.String, reflect.Struct:
			return &jsonSchema{Ref: d.schemaRef(typeName(t))}, nil
		default:
			// Named scalars are described inline by their kind.
		}
	}
	if d.storage != apispec.TOML && base64Bytes(t) {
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
	s := &jsonSchema{Type: "object", Description: d.typeDoc[typeName(t)]}
	for i := range fields {
		f := &fields[i]
		prop, err := d.schema(f.field.Type, f.nullable)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", typeName(t), f.name, err)
		}
		if s.Properties == nil {
			s.Properties = map[string]*jsonSchema{}
		}
		s.Properties[f.name] = prop.withDescription(d.fieldDoc[typeName(f.owner)][f.field.Name])
		if !f.optional {
			s.Required = append(s.Required, f.name)
		}
	}
	return s, nil
}

// routeJSONType names the type of a JSON document root in lang: t, or with
// array, a JSON array of t. Only a root that encodes as null is nullable.
func (d *docRegistry[C]) routeJSONType(t reflect.Type, array bool, lang Language) string {
	name := typeName(t)
	special := lookupSpecial(d.cfg, t)
	if special != nil {
		switch lang {
		case TypeScript:
			name = special.TSType
		case Kotlin:
			name = special.KTType
		case Swift:
			name = special.SwiftType
		default:
			panic("unsupported SDK language")
		}
	}
	if d.writesNull(t) {
		switch lang {
		case TypeScript:
			if !strings.HasSuffix(name, " | null") {
				name += " | null"
			}
		case Kotlin, Swift:
			if !strings.HasSuffix(name, "?") {
				name += "?"
			}
		default:
			panic("unsupported SDK language")
		}
	}
	if !array {
		return name
	}
	switch lang {
	case TypeScript:
		if strings.Contains(name, " | ") {
			name = "(" + name + ")"
		}
		return name + "[]"
	case Kotlin:
		return "List<" + name + ">"
	case Swift:
		return "[" + name + "]"
	default:
		panic("unsupported SDK language")
	}
}

// rootType returns the function naming the type of a JSON document root in
// lang, as [docRegistry.routeJSONType] does.
func (d *docRegistry[C]) rootType(lang Language) func(reflect.Type) string {
	return func(t reflect.Type) string { return d.routeJSONType(t, false, lang) }
}

// rootSchema describes a JSON document root like [docRegistry.routeJSONType]:
// a root that encodes as null admits null.
func (d *docRegistry[C]) rootSchema(t reflect.Type, array bool) (*jsonSchema, error) {
	s, err := d.schema(t, false)
	if err != nil {
		return nil, err
	}
	if d.writesNull(t) {
		s = s.orNull()
	}
	if array {
		s = &jsonSchema{Type: "array", Items: s}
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
func (d *docRegistry[C]) validateSDKTypes(out *outputPaths) error {
	v, err := newSDKTypeValidator(d, out)
	if err != nil {
		return err
	}
	if err := v.names(); err != nil {
		return err
	}
	return v.cycles()
}

// kotlinRootSerializer explicitly selects the serializer of a root holding
// Go base64 bytes or an apidto time type outside a struct, including nested
// containers: the file serializers of Types.kt do not apply to ApiClient.kt.
func (d *docRegistry[C]) kotlinRootSerializer(t reflect.Type) (string, bool) {
	switch t {
	case apidtoTimeType:
		return "InstantSerializer", true
	case apidtoDurationType:
		return "DurationSerializer", true
	}
	if lookupSpecial(d.cfg, t) != nil {
		return "", false
	}
	if t.Kind() == reflect.Pointer {
		if inner, ok := d.kotlinRootSerializer(t.Elem()); ok {
			return inner + ".nullable", true
		}
		return "", false
	}
	if base64Bytes(t) {
		return "ByteStringSerializer", true
	}
	switch t.Kind() {
	case reflect.Slice:
		if inner, ok := d.kotlinRootSerializer(t.Elem()); ok {
			return "ListSerializer(" + inner + ")", true
		}
	case reflect.Map:
		if inner, ok := d.kotlinRootSerializer(t.Elem()); ok {
			key, err := d.goTypeToKotlin(t.Key())
			if err != nil {
				return "", false
			}
			return "MapSerializer(serializer<" + key + ">(), " + inner + ")", true
		}
	default:
	}
	return "", false
}

// kotlinDecode returns the Kotlin expression decoding the JSON text x as a
// root of t.
func (d *docRegistry[C]) kotlinDecode(t reflect.Type, x string) string {
	if serializer, ok := d.kotlinRootSerializer(t); ok {
		return "json.decodeFromString(" + serializer + ", " + x + ")"
	}
	return "json.decodeFromString<" + typeName(t) + ">(" + x + ")"
}

// schemaFields returns the fields of struct t that the storage format reads,
// as described by [storageFields], or for an SDK the fields that
// encoding/json/v2 writes, as described by [docRegistry.sdkField].
func (d *docRegistry[C]) schemaFields(t reflect.Type) ([]schemaField, error) {
	if d.storage != "" {
		return storageFields(d.storage, t)
	}
	fields, err := sdkFields(d.cfg, t)
	if err != nil {
		return nil, err
	}
	_, queryOnly := d.queryOnly[t]
	out := make([]schemaField, len(fields))
	for i := range fields {
		if out[i], err = d.sdkField(&fields[i], !queryOnly); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// sdkField describes f as encoding/json/v2 writes it, following the presence
// rules of [apispec]. When encoded is set, it rejects an omitempty option that
// never omits f.
func (d *docRegistry[C]) sdkField(f *jsonField, encoded bool) (schemaField, error) {
	s := schemaField{jsonField: *f}
	t := f.field.Type
	switch {
	case f.omitZero:
		s.optional = true
		if !f.omitEmpty {
			if t.Kind() == reflect.Pointer {
				t = t.Elem()
			}
			s.nullable = d.writesNull(t)
		}
	case f.omitEmpty:
		empty, err := d.encodesEmpty(t)
		if err != nil {
			return schemaField{}, err
		}
		if empty {
			s.optional = true
		} else if encoded {
			return schemaField{}, fmt.Errorf("%s.%s: encoding/json/v2 never omits %s with omitempty; use omitzero or drop the option", f.owner, f.field.Name, t)
		}
	default:
		s.nullable = d.writesNull(t)
	}
	return s, nil
}

// writesNull reports whether encoding/json/v2 may write a value of t as null:
// a nil pointer or interface, or a SpecialTypes entry whose mapping admits
// null. A nil slice or map encodes as [] or {}.
func (d *docRegistry[C]) writesNull(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer || t.Kind() == reflect.Interface {
		return true
	}
	special := lookupSpecial(d.cfg, t)
	return special != nil && admitsNull(special)
}

// encodesEmpty reports whether encoding/json/v2 may write a value of t as
// null, "", [], or {}. A string, slice, map, pointer, or interface may; an
// array may only when its length is zero. A SpecialTypes entry of another kind
// may only when its mapping admits null. A struct may when it may omit each of
// its fields.
func (d *docRegistry[C]) encodesEmpty(t reflect.Type) (bool, error) {
	switch t.Kind() {
	case reflect.String, reflect.Slice, reflect.Map, reflect.Pointer, reflect.Interface:
		return true, nil
	case reflect.Array:
		return t.Len() == 0, nil
	default:
	}
	if special := lookupSpecial(d.cfg, t); special != nil {
		return admitsNull(special), nil
	}
	if t.Kind() != reflect.Struct {
		return false, nil
	}
	fields, err := d.schemaFields(t)
	if err != nil {
		return false, err
	}
	return !slices.ContainsFunc(fields, func(f schemaField) bool { return !f.optional }), nil
}

// addAPIDTODocs records the documentation of each apidto type among types,
// which the SDKs declare, replacing that of a same-named type of the source
// directory.
func (d *docRegistry[C]) addAPIDTODocs(fset *token.FileSet, types []reflect.Type) error {
	f, err := parser.ParseFile(fset, "apidto/error.go", apidtoErrorSource, parser.ParseComments)
	if err != nil {
		return err
	}
	dto := &docRegistry[C]{typeDoc: map[string]string{}, typeFile: map[string]string{}, fieldDoc: map[string]map[string]string{}}
	dto.addTypeDecls(fset, f, map[string]struct{}{})
	for _, t := range types {
		if t.PkgPath() != apidtoPkgPath {
			continue
		}
		n := typeName(t)
		d.typeDoc[n], d.typeFile[n], d.fieldDoc[n] = dto.typeDoc[n], dto.typeFile[n], dto.fieldDoc[n]
	}
	return nil
}

// addTypeDecls records the documentation and source file of the struct,
// string, slice, and map types that file declares, and adds the name of each
// string type to stringAliases.
func (d *docRegistry[C]) addTypeDecls(fset *token.FileSet, file *ast.File, stringAliases map[string]struct{}) {
	for _, decl := range file.Decls {
		genDecl, ok := decl.(*ast.GenDecl)
		if !ok || genDecl.Tok != token.TYPE {
			continue
		}
		for _, spec := range genDecl.Specs {
			typeSpec, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			switch t := ast.Unparen(typeSpec.Type).(type) {
			case *ast.StructType:
				var doc string
				if typeSpec.Doc != nil {
					doc = commentDoc(typeSpec.Doc)
				} else if genDecl.Doc != nil && len(genDecl.Specs) == 1 {
					doc = commentDoc(genDecl.Doc)
				}
				fn := filepath.Base(fset.Position(typeSpec.Pos()).Filename)
				d.typeFile[typeSpec.Name.Name] = fn
				if doc = strings.TrimSpace(doc); doc != "" {
					d.typeDoc[typeSpec.Name.Name] = doc
				}
				fieldDocs := map[string]string{}
				for _, field := range t.Fields.List {
					var fdoc string
					if field.Doc != nil {
						fdoc = commentDoc(field.Doc)
					} else if field.Comment != nil {
						fdoc = commentDoc(field.Comment)
					}
					if fdoc != "" {
						for _, name := range field.Names {
							fieldDocs[name.Name] = fdoc
						}
					}
				}
				if len(fieldDocs) > 0 {
					d.fieldDoc[typeSpec.Name.Name] = fieldDocs
				}
			case *ast.Ident:
				if t.Name == "string" {
					fn := filepath.Base(fset.Position(typeSpec.Pos()).Filename)
					stringAliases[typeSpec.Name.Name] = struct{}{}
					d.typeFile[typeSpec.Name.Name] = fn
					var doc string
					if typeSpec.Doc != nil {
						doc = commentDoc(typeSpec.Doc)
					} else if genDecl.Doc != nil && len(genDecl.Specs) == 1 {
						doc = commentDoc(genDecl.Doc)
					}
					if doc = strings.TrimSpace(doc); doc != "" {
						d.typeDoc[typeSpec.Name.Name] = doc
					}
				}
			case *ast.ArrayType, *ast.MapType:
				// Named slice type.
				fn := filepath.Base(fset.Position(typeSpec.Pos()).Filename)
				d.typeFile[typeSpec.Name.Name] = fn
				var doc string
				if typeSpec.Doc != nil {
					doc = commentDoc(typeSpec.Doc)
				} else if genDecl.Doc != nil && len(genDecl.Specs) == 1 {
					doc = commentDoc(genDecl.Doc)
				}
				if doc = strings.TrimSpace(doc); doc != "" {
					d.typeDoc[typeSpec.Name.Name] = doc
				}
			}
		}
	}
}

// admitsNull reports whether the target types of special hold any JSON value,
// null included.
func admitsNull(special *apispec.SpecialType) bool {
	return strings.Contains(special.TSType, "null") || strings.HasPrefix(special.TSType, "any") || strings.HasPrefix(special.TSType, "unknown") || special.SwiftType == "JSONValue" || special.KTType == "JsonElement"
}

// base64Bytes reports whether encoding/json/v2 writes t as a base64 string: a
// slice or an array of unnamed bytes. A nil slice encodes as "".
func base64Bytes(t reflect.Type) bool {
	return (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) && t.Elem().Kind() == reflect.Uint8 && t.Elem().PkgPath() == ""
}

// sdkFields returns the fields of SDK DTO t as [jsonFields] selects them. It
// rejects a field promoted through an embedded pointer, which a nil pointer
// omits, or through a struct outside SDKPackagePaths, whose documentation the
// generator does not load.
func sdkFields[C ~string](cfg *apispec.Config[C], t reflect.Type) ([]jsonField, error) {
	fields, err := jsonFields(t)
	if err != nil {
		return nil, err
	}
	for i := range fields {
		owner := t
		for _, j := range fields[i].index[:len(fields[i].index)-1] {
			sf := owner.Field(j)
			if sf.Type.Kind() == reflect.Pointer {
				return nil, fmt.Errorf("%s.%s: embedded pointer fields may be absent from JSON; embed by value or give the field a JSON name", owner, sf.Name)
			}
			if !isSDKPkg(cfg, sf.Type.PkgPath()) {
				return nil, fmt.Errorf("%s.%s: embedded struct package %q is not an SDK package; add it to SDKPackagePaths or give the field a JSON name", owner, sf.Name, sf.Type.PkgPath())
			}
			owner = sf.Type
		}
	}
	return fields, nil
}

// routeQueryFields resolves query tags on the DTO's visible JSON fields.
func routeQueryFields[C ~string](cfg *apispec.Config[C], r *apispec.Route) ([]queryField, error) {
	if r.Query == nil {
		return nil, nil
	}
	fields, err := sdkFields(cfg, r.Query)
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
			jsonName, opts := parseJSONTag(sf.Tag.Get("json"))
			if base.Kind() == reflect.Struct && (sf.Anonymous && jsonName == "" || slices.Contains(opts, "embed") || sf.Tag.Get("json") == "-") && !slices.Contains(active, base) {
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
	for i := range fields {
		f := &fields[i]
		name := f.field.Tag.Get("query")
		if name == "" || name == "-" {
			continue
		}
		if !isIdentifier(name) || slices.Contains(names, name) {
			return nil, fmt.Errorf("invalid or duplicate query field %q", name)
		}
		names = append(names, name)
		result = append(result, queryField{name: name, jsonName: f.name, field: f.field, owner: f.owner, optional: f.queryOptional()})
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("query type %s has no query-tagged JSON fields", r.Query)
	}
	return result, nil
}

// schemaField is a struct field as a format encodes it. A TOML field sets only
// the field, owner, and name of jsonField.
type schemaField struct {
	jsonField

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
	// wire converts a property holding a Date; nil for another property.
	wire *swiftWire
}

// swiftWire is how a Swift value holding a Date reads and writes apidto.Time
// seconds: typ is its type with Double for each Date, and decode and encode
// convert an expression between them.
type swiftWire struct {
	typ            string
	decode, encode func(x string) string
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
