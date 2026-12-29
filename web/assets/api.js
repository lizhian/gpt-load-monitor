/** @import * as Wire from "../contract" */

// Only the same-origin dashboard API is reachable from the browser.
/**
 * @template {object} T
 * @param {string} path
 * @param {string} failure
 * @param {{method?: string, input?: object, signal?: AbortSignal, priority?: RequestPriority, field?: keyof T}} [options]
 * @returns {Promise<T>}
 */
async function request(path, failure, { method = "GET", input, signal, priority, field } = {}) {
  /** @type {Record<string, string>} */
  const headers = { Accept: "application/json" };
  /** @type {RequestInit} */
  const options = { method, credentials: "same-origin", headers, signal, priority };
  if (input !== undefined) {
    headers["Content-Type"] = "application/json";
    options.body = JSON.stringify(input);
  }
  const response = await fetch(path, options);
  signal?.throwIfAborted();
  if (response.status === 401) {
    window.location.assign("/");
    throw new Error("请重新登录。");
  }
  if (!response.ok) {
    const problem = await response.json().catch(() => null);
    throw new Error(problem?.error || `${failure}（HTTP ${response.status}）`);
  }
  const body = await response.json();
  signal?.throwIfAborted();
  const expected = field ? body?.[field] : body;
  if (!expected || typeof expected !== "object" || Array.isArray(expected)) {
    throw new Error("监控接口返回格式无效");
  }
  return body;
}

/** @param {string} range @param {AbortSignal} signal @returns {Promise<Wire.DashboardResponse>} */
export function dashboard(range, signal) {
  return request(`/api/dashboard?range=${encodeURIComponent(range)}`, "监控接口返回异常状态", { signal });
}

/** @param {URLSearchParams} query @param {AbortSignal} signal @returns {Promise<Wire.ModelCacheData>} */
export function modelCacheRates(query, signal) {
  return request(`/api/model-cache-rates?${query}`, "缓存命中率暂时无法更新", { signal, priority: "low" });
}

/** @param {Wire.FastModeInput} input @returns {Promise<Wire.FastModeResponse>} */
export function saveFastMode(input) {
  // A successful save can have no status if the last target group disappeared.
  return request("/api/fast-mode", "保存 Fast 模式配置失败", { method: "PUT", input });
}

/** @param {Wire.ResetCreditPolicyInput} input @returns {Promise<Wire.ResetCreditResponse>} */
export function saveResetPolicy(input) {
  return request("/api/reset-credit-policy", "保存重置卡使用策略失败", {
    method: "PUT", input, field: "reset_credit_policy",
  });
}

/** @returns {Promise<Wire.ModelDetectStatus>} */
export function modelDetect() {
  return request("/api/model-detect", "模型检测状态暂时无法更新");
}

/** @param {Wire.ModelDetectConfigInput} input @returns {Promise<Wire.ModelDetectResponse>} */
export function saveDetection(input) {
  return request("/api/model-detect/config", "保存模型检测配置失败", { method: "PUT", input, field: "model_detect" });
}

/** @returns {Promise<Wire.ModelDetectResponse>} */
export function runDetection() {
  return request("/api/model-detect/run", "触发模型检测失败", { method: "POST", field: "model_detect" });
}
