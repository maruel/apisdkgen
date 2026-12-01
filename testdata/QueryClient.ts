// Exercises typed URL queries independently of JSON bodies and SSE URLs.
import { APIError, createApiClient } from "./api.gen";
import { testGeneratedErrorCodeBadRequest, type ErrorResponse, type testGeneratedErrorCode } from "./types.gen";

declare const process: { argv: string[] };
const base = process.argv[2];
const urls: string[] = [];
class FixtureEventSource {
  constructor(url: string) { urls.push(url); }
  addEventListener() {}
}
Object.assign(globalThis, { EventSource: FixtureEventSource });
async function main() {
  const client = createApiClient((url, init) => fetch(base + url, init));
  const query = { limit: 0, unread: false, text: "a +&雪", ids: "a,b", extra: "ignored" };
  if ((await client.list("full", query)).kind !== "listed") throw new Error("query response failed");
  await client.list("blank", {...query, text: ""});
  await client.list("empty", { extra: "ignored" });
  await client.update(query, {kind: "request"}, {"X-Test": "expected"});
  await client.reuse(query, {limit:null, unread:null, text:null, ids:null, extra:"body"});
  if ((await client.rootArray()).length !== 0) throw new Error("nil root array");
  await client.queryOnlyEmpty({}); await client.queryOnlyValue({since:"x"});
  if (await client.rootBytesHeaders({"X-Test":"expected"}) !== "AAH/") throw new Error("header byte response");
  if (await client.rootBytes("AAH/") !== "AAH/" || JSON.stringify(await client.rootNestedBytes(["AAH/", ""])) !== '["AAH/",""]') throw new Error("base64 root");
  const mappedBytes = await client.rootBytesMap({x:"AAH/", empty:""});
  if (Object.keys(mappedBytes).length !== 2 || mappedBytes.x !== "AAH/" || mappedBytes.empty !== "") throw new Error("base64 map root");
  if ((await client.rootList([])).length !== 0 || Object.keys(await client.rootMap({})).length !== 0) throw new Error("empty root");
  try {
    await client.rateLimited();
    throw new Error("rate limit was not rejected");
  } catch (error) {
    if (!(error instanceof APIError) || error.status !== 429 || error.code !== "UNKNOWN" || error.message !== "rate limit exceeded\n" || error.retryAfter !== "7" || !/^[A-Za-z0-9_-]{22}$/.test(error.requestId ?? "")) throw error;
  }
  try {
    await client.failed({"X-Request-ID": "caller id"});
    throw new Error("error response was not rejected");
  } catch (error) {
    if (!(error instanceof APIError) || error.status !== 400 || error.code !== testGeneratedErrorCodeBadRequest || error.message !== "bad item" || error.details?.id !== "x" || error.retryAfter !== null || !error.requestId || error.requestId === "caller id") throw error;
  }
  const code: testGeneratedErrorCode = ({ error: { code: testGeneratedErrorCodeBadRequest, message: "", request_id: "r" } } satisfies ErrorResponse).error.code;
  void code;
  client.events(query, {onMessage() {}, onError(error) { throw error; }});
  client.namedEvents(query, {onMessage() {}, onError(error) { throw error; }});
  for (const url of urls) {
    const parsed = new URL(url, base);
    if (parsed.searchParams.size !== 4 || parsed.searchParams.get("limit") !== "0" || parsed.searchParams.get("unread_only") !== "false" || parsed.searchParams.get("q") !== "a +&雪" || parsed.searchParams.get("ids") !== "a,b") throw new Error("SSE query encoding failed");
  }
  if (urls.length !== 2) throw new Error("SSE routes missing");
}
void main();
