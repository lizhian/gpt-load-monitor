// Only the same-origin dashboard API is reachable from the browser.
/**
 * @param {string} path
 * @param {string} failure
 * @param {{method?: string, input?: object, signal?: AbortSignal, priority?: RequestPriority, field?: string}} [options]
 */
async function request(path, failure, { method = "GET", input, signal, priority, field } = {}) {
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

export function dashboard(range, signal) {
  return request(`/api/dashboard?range=${encodeURIComponent(range)}`, "监控接口返回异常状态", { signal });
}

export function modelCacheRates(query, signal) {
  return request(`/api/model-cache-rates?${query}`, "缓存命中率暂时无法更新", { signal, priority: "low" });
}

export function saveFastMode(input) {
  // A successful save can have no status if the last target group disappeared.
  return request("/api/fast-mode", "保存 Fast 模式配置失败", { method: "PUT", input });
}

export function saveResetPolicy(input) {
  return request("/api/reset-credit-policy", "保存重置卡使用策略失败", {
    method: "PUT", input, field: "reset_credit_policy",
  });
}

export function modelDetect() {
  return request("/api/model-detect", "模型检测状态暂时无法更新");
}

export function saveDetection(input) {
  return request("/api/model-detect/config", "保存模型检测配置失败", { method: "PUT", input, field: "model_detect" });
}

export function runDetection() {
  return request("/api/model-detect/run", "触发模型检测失败", { method: "POST", field: "model_detect" });
}
