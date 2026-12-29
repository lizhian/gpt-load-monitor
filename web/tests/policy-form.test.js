import assert from "node:assert/strict";
import test from "node:test";
import { bindPolicyForm, detectionInput, fastModeInput, resetConditions, resetPolicyInput } from "../assets/policy-form.js";

function field(value, min = 0, max = "") {
  return { value: String(value), min: String(min), max: String(max) };
}

test("Fast inputs respect the active mode, cents and the rendered limit", () => {
  for (const value of ["", "1.001", "-1", "1e3", "1.0.1", "9.01"]) {
    assert.throws(() => fastModeInput("auto", field(value, 0, 9)), /安全额度临界值/);
  }
  for (const value of ["0", "8.25", "9.00"]) {
    assert.deepEqual(fastModeInput("auto", field(value, 0, 9)), { mode: "auto", threshold_usd: Number(value) });
  }
  for (const value of ["0", "1.5", "9007199254740992"]) {
    assert.throws(() => fastModeInput("reset_credits", null, field(value, 1)), /正整数/);
  }
  assert.deepEqual(fastModeInput("reset_credits", null, field("3", 1)), { mode: "reset_credits", reset_credit_threshold: 3 });
  for (const mode of ["always_on", "always_off"]) assert.deepEqual(fastModeInput(mode), { mode });
});

test("manual, quota, expiry and either produce independent patches with explicit zero guards", () => {
  const fields = { window: "both", percent: field(0, 0, 99), guard: field(0, 0, 20), minutes: field(20, 1, 20) };
  assert.deepEqual(resetPolicyInput(fields), { mode: "manual" });
  assert.deepEqual(resetPolicyInput({ ...fields, expiry: true, percent: field("invalid") }), { mode: "expiry", minutes: 20 });
  const quota = { mode: "quota", percent: 0, window: "both", weekly_reset_guard_minutes: 0 };
  assert.deepEqual(resetPolicyInput({ ...fields, quota: true, minutes: field("") }), quota);
  assert.deepEqual(resetPolicyInput({ ...fields, quota: true, expiry: true }), { ...quota, mode: "either", minutes: 20 });
  for (const invalid of [{ minutes: field(0, 1, 20) }, { percent: field(100, 0, 99) }, { guard: field(21, 0, 20) }]) {
    assert.throws(() => resetPolicyInput({ ...fields, ...invalid, quota: true, expiry: true }), /整数/);
  }
});

test("detection requires a model only when enabled and follows the rendered interval bounds", () => {
  const model = value => ({ value, dataset: { maxCodePoints: "5" } });
  assert.deepEqual(detectionInput(false, model("  "), field(2, 2, 6), "auto"),
    { enabled: false, model_id: "", interval_minutes: 2, protocol: "auto" });
  assert.equal(detectionInput(true, model("  model "), field(6, 2, 6), "messages").model_id, "model");
  assert.throws(() => detectionInput(true, model(" "), field(2, 2, 6), "auto"), /模型 ID/);
  const full = "𠀀".repeat(5);
  assert.equal(detectionInput(true, model("  " + full + "\u0085"), field(6, 2, 6), "auto").model_id, full);
  assert.throws(() => detectionInput(false, model(full + "x"), field(6, 2, 6), "auto"), /5 个字符/);
  for (const value of [1, 7, "3.0", "", "5e-1"]) {
    assert.throws(() => detectionInput(false, model("x"), field(value, 2, 6), "auto"), /2 到 6/);
  }
});

test("model drafts trim only edge whitespace and reject long internal runs", () => {
  const submitted = value => detectionInput(true,
    { value, dataset: { maxCodePoints: "5" } }, field(2, 1, 3), "auto").model_id;
  const padding = " ".repeat(80000);
  assert.equal(submitted(padding + "a  𠀀b" + padding), "a  𠀀b");
  assert.throws(() => submitted("a" + padding + "b"), /5 个字符/);
  assert.equal(submitted("\u0085\u3000x\u00a0"), "x");
  assert.equal(submitted("\uFEFFx"), "\uFEFFx");
});

test("dirty forms survive refreshes and rejected saves, and serialize submissions", async () => {
  const apply = {}, hint = { dataset: {} };
  const listeners = {};
  const form = {
    querySelector: selector => selector.includes("submit") ? apply : hint,
    querySelectorAll: () => [apply],
    addEventListener: (name, callback) => { listeners[name] = callback; },
  };
  const submit = () => listeners.submit({ preventDefault() {} });
  let calls = 0;
  let finish;
  const editor = bindPolicyForm(form, () => {
    calls++;
    return new Promise((resolve, reject) => { finish = calls === 1 ? reject : resolve; });
  }, () => editor.update(true));

  editor.update(false);
  await submit();
  assert.equal(calls, 0);
  editor.update(true);
  listeners.input();
  editor.update(true);
  assert.equal(editor.pristine, false);
  assert.equal(hint.dataset.state, "dirty");
  const first = submit();
  await submit();
  assert.equal(calls, 1);
  assert.equal(apply.disabled, true);
  finish(new Error("rejected"));
  await first;
  assert.equal(editor.error, "rejected");
  assert.equal(editor.pristine, false);
  assert.equal(apply.disabled, false);
  listeners.input();
  assert.equal(editor.error, null);
  const retry = submit();
  finish();
  await retry;
  assert.equal(editor.pristine, true);
  assert.equal(hint.hidden, true);
});

test("reset checkboxes round-trip the saved policy mode", () => {
  const values = { window: "weekly", percent: field(0), guard: field(0), minutes: field(5, 1) };
  for (const mode of ["manual", "quota", "expiry", "either"]) {
    const patch = resetPolicyInput({ ...values, ...resetConditions(mode) });
    assert.equal(patch.mode, mode);
  }
});
