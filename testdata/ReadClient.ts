// Checks negotiated and legacy responses through the generated TypeScript SDK.
import { APIError, createApiClient, type FetchFn } from "./api.gen";

declare const process: { argv: string[] };
async function main() {
  const send: FetchFn = (url, init) => fetch(process.argv[2] + url, init);
  const client = createApiClient(send, { preferProtobuf: true });
  const headers = {
    "Content-Type": "application/protobuf",
    "Protobuf-Message": "readsdk.v1.testReadings",
  };
  // A custom fetch may reuse its backing buffer or deliver empty chunks.
  const chunked = createApiClient(async () => {
    const byte = new Uint8Array(1);
    const stream = new ReadableStream<Uint8Array>({
      pull(controller) {
        const next = chunks.shift();
        if (next === undefined) controller.close();
        else if (next === null) controller.enqueue(new Uint8Array());
        else { byte[0] = next; controller.enqueue(byte); }
      },
    }, { highWaterMark: 0 });
    return new Response(stream, { headers });
  }, { preferProtobuf: true });
  const chunks = [18, null, 1, 65];
  if ((await chunked.readStats("binary")).warning !== "A") throw new Error("chunked response failed");
  for (const value of [
    await createApiClient(send).readStats("default"),
    await client.ordinary(), await client.readStats("legacy"), await client.readStats("binary"), await client.readStats("large"),
  ]) {
    const [sample, zero] = value.items;
    const maximum = "18446744073709551615";
    if (zero.escaped !== "$id\"\\\u0001") throw new Error("incorrect string escaping");
    if (sample.owner !== maximum || sample.parent !== "0" || sample.alternate !== maximum ||
        sample.related.join(",") !== "0," + maximum || zero.owner !== "0" ||
        "parent" in zero || zero.alternate !== null || zero.related.length) throw new Error("incorrect ID");
    if (value.warning !== "retained" || value.items.length !== 2 || sample.id !== "雪" ||
        sample.delta !== -(2 ** 63) || zero.delta !== 0 ||
        sample.count !== 4503599627370499 || sample.rate !== 23.5 || sample.at.getTime() !== -1234 ||
        sample.took !== 1.501 || zero.id !== "" || zero.count !== 0 ||
        zero.at.getTime() !== 0 || zero.took !== 0) throw new Error("incorrect sample");
  }
  const summarize = (v: Awaited<ReturnType<typeof client.readStats>>) =>
    JSON.stringify(v.items.map(i => [i.at.getTime(), i.took, i.owner, i.parent, i.related]));
  if (summarize(await client.readStats("official")) !== summarize(await client.readStats("official-json"))) {
    throw new Error("official protobuf values differ from REST JSON");
  }
  for (const mode of process.argv.slice(3)) {
    const expected = mode.startsWith("header-")
      ? "Invalid Protobuf-Message header, expected readsdk.v1.testReadings"
      : "Malformed protobuf response";
    await client.readStats(mode).then(() => { throw new Error("accepted " + mode); }, (e) => {
      if (e.message !== expected) throw e;
    });
  }
  const decode = (bytes: number[]) => createApiClient(async () =>
    new Response(new Uint8Array(bytes), { headers }),
    { preferProtobuf: true }).readStats("binary");
  for (const id of ["a", "cpu0", "cpu10", "abcd雪", "abc雪", "abcdefghijklmnop", "abcdefghijklmnopq", "\uFEFFtext"]) {
    const text = new TextEncoder().encode(id);
    const result = await decode([10, text.length + 2, 34, text.length, ...text, 18, 1, 65]);
    if (result.items[0].id !== id || result.warning !== "A") throw new Error("incorrect nested string");
  }
  const max = [...Array(9).fill(255), 1];
  const wide = await decode([10, 22, 16, ...max, 40, ...max]);
  if (wide.items[0].count !== Number(0xffffffffffffffffn) || wide.items[0].delta !== -1) {
    throw new Error("incorrect 64-bit conversion");
  }
  // A malformed child must not consume bytes belonging to its parent.
  for (const bytes of [
    [10, 1, 16, 1], [10, 2, 34, 1, 65], [10, 2, 25, 0, ...Array(7).fill(0)],
    [10, 4, 34, 2, 65, 255], [10, 11, 16, ...Array(9).fill(255), 2],
    [128, 128, 128, 128, 16], [27, 36], [12],
  ]) {
    await decode(bytes).then(() => { throw new Error("accepted malformed message"); }, (e) => {
      if (e.message !== "Malformed protobuf response") throw e;
    });
  }
  const empty = await client.readStats("empty");
  if (empty.items.length || empty.warning !== undefined) throw new Error("incorrect empty response");
  await client.readStats("truncated").then(() => { throw new Error("accepted truncated message"); }, () => {});
  await client.readStats("error").then(() => { throw new Error("accepted error"); }, (e) => {
    if (!(e instanceof APIError) || e.status !== 400 || e.code !== "BAD_REQUEST") throw e;
  });
}
void main();
