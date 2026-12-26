import assert from "node:assert/strict";
import { test } from "node:test";

import { money, total } from "../src/tip.js";

test("total adds the tip", () => {
  assert.equal(total(1000, 15), 1150);
  assert.throws(() => total(-1, 10), RangeError);
});

test("money has two decimals", () => {
  assert.equal(money(1150), "11.50");
});
