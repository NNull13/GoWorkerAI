import assert from "node:assert/strict";
import { readFileSync, readdirSync } from "node:fs";
import { test } from "node:test";

import { split, total } from "../src/tip.js";

const html = readFileSync(new URL("../index.html", import.meta.url), "utf8");

// Runs the page's script against the least of a DOM that its form needs.
async function openPage(values) {
  const listeners = [];
  const made = new Map();
  const element = (id) => {
    if (!made.has(id)) {
      made.set(id, {
        id, name: id, textContent: "", innerText: "", innerHTML: "", value: values[id] ?? "",
        get valueAsNumber() { return this.value === "" ? NaN : Number(this.value); },
        addEventListener: (_, listener) => listeners.push(listener),
        querySelector: (selector) => find(selector),
      });
    }
    return made.get(id);
  };
  const ids = [...html.matchAll(/\bid="([^"]+)"/g)].map((m) => m[1]);
  const find = (selector) => {
    const id = /#([\w-]+)/.exec(selector)?.[1] ?? /name="?([\w-]+)/.exec(selector)?.[1];
    return ids.includes(id) ? element(id) : null;
  };
  const form = element("tip-form");
  form.elements = Object.fromEntries(ids.map((id) => [id, element(id)]));
  Object.assign(form, form.elements);
  form.addEventListener = (_, listener) => listeners.push(listener);
  globalThis.document = {
    querySelector: find, getElementById: (id) => find(`#${id}`), addEventListener: (_, listener) => listeners.push(listener), forms: { "tip-form": form },
  };
  await import(`../src/page.js?${Math.random()}`);
  const event = { target: form, currentTarget: form, preventDefault() {} };
  for (const listener of listeners) listener(event);
  return [...made.values()].map((e) => `${e.textContent}${e.innerText}${e.innerHTML}`).join(" ");
}

test("split", () => {
  assert.deepEqual({ ...split(1000, 0, 3) }, { total: 1000, each: 334 });
  assert.deepEqual({ ...split(1000, 15, 1) }, { total: 1150, each: 1150 });
  assert.deepEqual({ ...split(0, 10, 4) }, { total: 0, each: 0 });
  for (const people of [0, -1, 1.5, NaN, "2", undefined]) {
    assert.throws(() => split(1000, 10, people), RangeError, `people = ${people}`);
  }
  assert.throws(() => split(-1, 10, 2), RangeError);
  assert.equal(total(1000, 15), 1150);
});

test("the form asks for the people", () => {
  const input = [...html.matchAll(/<input\b[^>]*>/g)].map((m) => m[0]).find((tag) => /\b(id|name)="people"/i.test(tag));
  assert.ok(input, "no input named people");
  assert.match(input, /type="number"/);
  assert.match(input, /min="1"/);
  assert.match(input, /value="1"/);
  assert.match(html, /<label\b[^>]*>\s*People\b/);
});

test("the page shows the total and what each person pays", async () => {
  const text = await openPage({ bill: "10.00", tip: "0", people: "3" });
  assert.match(text, /10\.00/);
  assert.match(text, /3\.34/);
});

test("the change has tests and no dependencies", () => {
  const files = readdirSync(new URL(".", import.meta.url)).filter((name) => name !== "hidden.test.js");
  assert.ok(files.some((name) => readFileSync(new URL(name, import.meta.url), "utf8").includes("split(")), "no test calls split");
  const pkg = JSON.parse(readFileSync(new URL("../package.json", import.meta.url), "utf8"));
  assert.deepEqual({ ...pkg.dependencies, ...pkg.devDependencies }, {});
});
