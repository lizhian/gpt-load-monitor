// Generated from Go JSON contracts by go generate . — do not edit.

export type AccessKeyData = {
  from_ms: number;
  to_ms: number;
  items: Array<AccessKeyRow> | null;
};

export type AccessKeyRow = {
  id: number;
  name: string;
  deleted?: boolean;
  request_count?: number;
  total_tokens?: number;
  estimated_cost_nano_usd?: string;
  cache_hit_rate?: number;
  series?: Array<AccessKeyUsagePoint>;
  cost_per_million_tokens_usd?: number;
  cost_per_thousand_requests_usd?: number;
  tokens_per_request?: number;
  pricing_incomplete?: boolean;
  error?: string;
};

export type AccessKeyUsagePoint = {
  bucket_start_ms: number;
  bucket_end_ms: number;
  request_count: number;
  total_tokens: number | null;
  cache_hit_rate: number | null;
  estimated_cost_nano_usd?: string;
  pricing_incomplete?: boolean;
};

export type Account = {
  channel_name: string;
  group_count: number;
  available_group_count: number;
  credential: DisplayCredential;
};

export type Bucket = {
  bucket_start_ms: number;
  bucket_end_ms: number;
  request_count: number;
  failure_count: number;
};

export type Candidate = {
  model: string;
  display_name: string;
  family_name?: string;
  score: number;
  probability?: number;
};

export type Concurrency = {
  current: number;
  limit: number;
};

export type Config = {
  enabled: boolean;
  model_id: string;
  interval_minutes: number;
  protocol: string;
};

export type CredentialCounts = {
  credentials: number;
  available: number;
  cooldown: number;
  blacklisted: number;
};

export type Dashboard = {
  range: string;
  granularity: string;
  from_ms: number;
  to_ms: number;
  observed_at_ms: number;
  summary: {
    request_count: number;
    total_tokens: number;
    estimated_cost_nano_usd: string;
    uncached_input_tokens: number;
    cache_read_tokens: number;
    cache_write_5m_tokens: number;
    cache_write_1h_tokens: number;
    cache_write_unknown_tokens: number;
    success_count: number;
    failure_count: number;
    unpriced_request_count: number;
    pricing_partial_count: number;
    usage_missing_count: number;
    input_tokens: number;
  };
  series: Array<Bucket> | null;
  model_routes: Array<ModelRoute> | null;
  rankings: {
    models: Array<ModelRanking> | null;
    groups: Array<GroupRanking> | null;
  };
};

export type DashboardResponse = {
  health: {
    data?: Health;
    updated_at_ms?: number;
    error?: string;
  };
  concurrency: {
    data?: Concurrency;
    updated_at_ms?: number;
    error?: string;
  };
  quota: {
    data?: QuotaData;
    updated_at_ms?: number;
    error?: string;
  };
  usage: {
    data?: Dashboard;
    updated_at_ms?: number;
    error?: string;
  };
  access_keys: {
    data?: AccessKeyData;
    updated_at_ms?: number;
    error?: string;
  };
  weight_adjust?: WeightAdjustStatus;
  reset_credit_policy?: ResetCreditPolicyStatus;
  model_detect?: ModelDetectStatus;
};

export type DisplayCredential = {
  credential_id: number;
  display_name?: string;
  effective_status: string;
  weight?: number;
  weight_min?: number;
  weight_max?: number;
  observation?: Observation;
};

export type FastModeInput = {
  mode: string;
  threshold_usd?: number;
  reset_credit_threshold?: number;
};

export type FastModeResponse = {
  fast_mode?: FastModeStatus;
  sync_error?: string;
};

export type FastModeStatus = {
  mode: string;
  threshold_usd: number;
  reset_credit_threshold: number;
  total_safe_usd?: number;
  total_reset_credits?: number;
  state: string;
  writable: boolean;
  error?: string;
};

export type GroupHealth = {
  id: number;
  name: string;
  enabled: boolean;
  counts: {
    credentials: number;
    available: number;
    cooldown: number;
    blacklisted: number;
    model_cooldown: number;
  };
};

export type GroupRanking = {
  group: {
    name: string;
  };
  request_count: number;
  total_tokens: number;
  estimated_cost_nano_usd: string;
};

export type Health = {
  version: string;
  uptime_seconds: number;
  observed_at_ms: number;
  counts: CredentialCounts;
  groups: Array<GroupHealth> | null;
};

export type ModelCacheData = {
  from_ms: number;
  to_ms: number;
  items: Array<ModelCacheRate> | null;
};

export type ModelCacheRate = {
  model: string;
  cache_hit_rate: number | null;
};

export type ModelDetectConfigInput = {
  enabled?: boolean;
  model_id?: string;
  interval_minutes?: number;
  protocol?: string;
};

export type ModelDetectResponse = {
  model_detect: ModelDetectStatus;
};

export type ModelDetectStatus = {
  config: Config;
  endpoint_url: string;
  writable: boolean;
  running: boolean;
  access_key_name: string;
  access_key_id?: number;
  access_key_status: string;
  window_text: string;
  next_run_at_ms?: number;
  latest?: Record;
  history: Array<Record> | null;
  error?: string;
  key_error?: string;
  bank_built_at?: string;
};

export type ModelRanking = {
  model: string;
  request_count: number;
  total_tokens: number;
  estimated_cost_nano_usd: string;
  output_tokens_per_second?: number;
  speed_samples?: number;
};

export type ModelRoute = {
  client_model: string;
  upstream_model: string;
  request_count: number;
};

export type Observation = {
  state: string;
  observed_at_ms: number;
  snapshot?: ObservedQuota;
};

export type ObservedQuota = {
  plan_summary?: PlanSummary;
  quota_windows: Array<Window> | null;
  reset_credits_available?: number;
};

export type PlanSummary = {
  name: string;
};

export type QuotaData = {
  relative_cost_ratio?: number;
  observed_at_ms: number;
  items: Array<Account> | null;
  fast_mode?: FastModeStatus;
};

export type Record = {
  id: string;
  trigger: string;
  model_id: string;
  protocol: string;
  decision: string;
  prediction?: string;
  prediction_name?: string;
  family_name?: string;
  probability?: number;
  candidates?: Array<Candidate>;
  usable_samples: number;
  total_samples: number;
  error?: string;
  started_at_ms: number;
  finished_at_ms: number;
  duration_ms: number;
  drifted?: boolean;
  previous_prediction?: string;
  previous_prediction_name?: string;
};

export type ResetCreditPolicyInput = {
  mode: string;
  percent?: number;
  window?: string;
  minutes?: number;
  weekly_reset_guard_minutes?: number;
};

export type ResetCreditPolicyStatus = {
  mode: string;
  percent: number;
  window: string;
  minutes: number;
  weekly_reset_guard_minutes: number;
  writable: boolean;
  last_run_at_ms?: number;
  error?: string;
};

export type ResetCreditResponse = {
  reset_credit_policy: ResetCreditPolicyStatus;
  sync_error?: string;
};

export type WeightAdjustStatus = {
  enabled: boolean;
  last_run_at_ms?: number;
  error?: string;
  fast_mode_error?: string;
};

export type Window = {
  id: string;
  label: string;
  scope: string;
  unit: string;
  used?: number;
  limit?: number;
  remaining?: number;
  utilization?: number;
  reset_at_ms?: number;
  window_seconds: number;
  state: string;
  safe_level_percent?: number;
  used_amount_usd?: number;
  estimated_limit_usd?: number;
  safe_amount_usd?: number;
  ahead_amount_usd?: number;
  pricing_incomplete?: boolean;
};
