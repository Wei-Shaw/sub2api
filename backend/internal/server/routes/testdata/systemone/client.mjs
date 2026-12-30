// Exercise a loopback Sub2API test gateway using @typesafe-ai/sdk 0.7.0.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

const [baseURL, red, blue, mode] = process.argv.slice(2);
assert.match(baseURL, /^http:\/\/127\.0\.0\.1:\d+$/);
const { TypeSafeClient, image, choice, noul, score, box } = await import(
  process.env.SYSTEMONE_JS_SDK ? pathToFileURL(process.env.SYSTEMONE_JS_SDK) : "@typesafe-ai/sdk"
);
const client = new TypeSafeClient({
  apiKey: "local-test", baseURL, retry: { maxRetries: 0 },
  ...(mode === "plain" ? { compression: false } : {}),
});
const listing = await client.models.list().withResponse();
assert(listing.requestId);
assert.deepEqual(listing.data.map(model => model.name), ["QwenJev"]);
const screen = image(readFileSync(red));
const example = image(readFileSync(blue));
const { data, requestId } = await client.systemOne({
  model: "QwenJev",
  state: { screen },
  questions: mode === "box" ? { target: box("Locate the button") } : {
    compare: choice(`Compare with ${example}`, { yes: { example: [example] }, no: { example: [] } }),
    present: noul("Is a screen visible?"),
    rating: score("Rate coverage", ["none", "full"]),
  },
}, { headers: { "TypeSafe-Danger-Zone-Images": "true" } }).withResponse();
assert.equal(requestId, "sdk-request");
if (mode === "box") {
  assert.equal(data.answers.target.box.left, 0.3);
} else {
  assert.equal(data.answers.compare.choice, "yes");
  assert.equal(data.answers.present.noul, 0.75);
  assert.equal(data.answers.rating.score, 0.75);
}
assert.equal(data.usage.input_tokens, 555);
assert.equal(data.usage.output_tokens, 0);
