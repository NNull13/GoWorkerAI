import assert from "node:assert/strict";
import { test } from "node:test";

import { split } from "../src/tip.js";

test("split rounds up", () => {
  assert.deepEqual(split(1000, 0, 3), { total: 1000, each: 334 });
});
