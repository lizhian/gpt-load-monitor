package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gpt-load-monitor/internal/gptload"
	"gpt-load-monitor/internal/period"
)

func (a *app) handler() http.Handler {
	assets, err := fs.Sub(web, "web/assets")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", a.viewer.index)
	mux.HandleFunc("POST /login", a.viewer.login)
	mux.HandleFunc("POST /logout", a.viewer.logout)
	api := func(pattern string, handler http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !a.viewer.authenticated(r) {
				writeError(w, http.StatusUnauthorized, "请重新登录。")
				return
			}
			if !a.autoWeightEnabled && r.Method != http.MethodGet && r.Method != http.MethodHead {
				writeError(w, http.StatusForbidden, "当前已关闭自动管理（AUTO_WEIGHT_ENABLED=false），看板处于只读模式。")
				return
			}
			handler(w, r)
		})
	}
	api("GET /api/dashboard", a.dashboard)
	api("GET /api/model-cache-rates", a.modelCacheRates)
	api("PUT /api/fast-mode", policyHandler(a.updateFastMode, errFastModeSave))
	api("PUT /api/reset-credit-policy", policyHandler(a.updateResetCreditPolicy, errResetCreditSave))
	api("GET /api/model-detect", a.getModelDetect)
	api("PUT /api/model-detect/config", policyHandler(a.updateModelDetectConfig, errModelDetectSave))
	api("POST /api/model-detect/run", a.runModelDetect)
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.FileServerFS(assets)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	return securityHeaders(http.NewCrossOriginProtection().Handler(mux))
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers := w.Header()
		headers.Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		headers.Set("X-Content-Type-Options", "nosniff")
		headers.Set("Referrer-Policy", "no-referrer")
		headers.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("send dashboard JSON: %v", err)
	}
}

// Policy updates distinguish invalid input, failed persistence, and a
// successful commit followed by a failed upstream sync (200 + sync_error).
func policyHandler[Input, Output any](update func(context.Context, Input) (Output, error), saveFailure error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input Input
		if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 4096), &input); err != nil {
			writeError(w, http.StatusBadRequest, "配置请求格式无效。")
			return
		}
		result, err := update(r.Context(), input)
		if err != nil {
			code := http.StatusBadRequest
			if errors.Is(err, saveFailure) {
				code = http.StatusInternalServerError
			}
			writeError(w, code, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}

const dashboardTimeout = 13 * time.Second

func (a *app) dashboard(w http.ResponseWriter, r *http.Request) {
	preset, ok := period.Parse(r.URL.Query().Get("range"))
	if !ok {
		writeError(w, http.StatusBadRequest, "请选择有效的统计时间范围。")
		return
	}

	writeJSON(w, http.StatusOK, a.dashboardData(r.Context(), preset))
}

type fastModeResponse struct {
	FastMode  *fastModeStatus `json:"fast_mode,omitempty"`
	SyncError string          `json:"sync_error,omitempty"`
}

func (a *app) updateFastMode(ctx context.Context, input fastModeInput) (fastModeResponse, error) {
	validated, err := a.fastMode.Apply(input)
	if err != nil {
		return fastModeResponse{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, dashboardTimeout)
	defer cancel()

	var snap subscriptionSnapshot
	source := "订阅额度"
	if validated.Mode == fastModePolicyAlwaysOn || validated.Mode == fastModePolicyAlwaysOff {
		source = "目标分组列表"
		var groups gptload.Groups
		groups, err = a.upstream.Groups(ctx)
		snap.FastTargets = fastModeTargets(groups.Items)
	} else {
		snap, err = loadSubscriptionSnapshot(ctx, a.upstream, a.now())
	}

	var status *fastModeStatus
	var syncErrMsg string
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("GPT-Load fast mode %s: %v", source, err)
		}
		syncErrMsg = source + "拉取失败，配置已保存，将于下轮定时任务重试。"
		status = &fastModeStatus{
			fastModeConfig: validated,
			State:          fastModeStateUnknown,
			Writable:       a.autoWeightEnabled,
			Error:          "Fast 模式状态暂时无法更新。",
		}
	} else {
		if err := syncFastMode(ctx, a.upstream, snap, validated); err != nil {
			syncErrMsg = err.Error()
		}
		status = loadFastModeStatus(ctx, a.upstream, snap, validated, a.autoWeightEnabled)
	}
	a.adjuster.recordFastModeError(syncErrMsg)
	return fastModeResponse{FastMode: status, SyncError: syncErrMsg}, nil
}

type resetCreditResponse struct {
	Policy    resetCreditPolicyStatus `json:"reset_credit_policy"`
	SyncError string                  `json:"sync_error,omitempty"`
}

func (a *app) updateResetCreditPolicy(ctx context.Context, input resetCreditPolicyInput) (resetCreditResponse, error) {
	runner := a.resetCredits
	if err := runner.Save(input); err != nil {
		return resetCreditResponse{}, err
	}
	var syncError string
	if input.Mode != "manual" {
		ctx, cancel := context.WithTimeout(ctx, dashboardTimeout)
		defer cancel()
		if err := runner.RunOnce(ctx); err != nil {
			syncError = err.Error()
		}
	}
	return resetCreditResponse{runner.store.Status(a.autoWeightEnabled), syncError}, nil
}

type modelDetectResponse struct {
	ModelDetect modelDetectStatus `json:"model_detect"`
}

func (a *app) getModelDetect(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.modelDetect.Status(a.autoWeightEnabled))
}

func (a *app) updateModelDetectConfig(_ context.Context, input modelDetectConfigInput) (modelDetectResponse, error) {
	status, err := a.modelDetect.SaveConfig(input)
	return modelDetectResponse{status}, err
}

func (a *app) runModelDetect(w http.ResponseWriter, _ *http.Request) {
	status, err := a.modelDetect.StartManualRun()
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, errModelDetectModelRequired) {
			code = http.StatusBadRequest
		} else if errors.Is(err, errModelDetectRunning) {
			code = http.StatusConflict
		}
		writeError(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, modelDetectResponse{status})
}

func (a *app) modelCacheRates(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	preset, ok := period.Parse(query.Get("range"))
	models := query["model"]
	if err != nil || !ok || len(query["range"]) != 1 || len(models) == 0 || len(models) > 10 {
		writeError(w, http.StatusBadRequest, "请选择有效的统计时间范围和模型。")
		return
	}
	for _, model := range models {
		if model == "" || len(model) > 255 || !utf8.ValidString(model) || strings.TrimSpace(model) != model ||
			strings.ContainsFunc(model, unicode.IsControl) {
			writeError(w, http.StatusBadRequest, "请选择有效的模型。")
			return
		}
	}
	data, err := a.modelCache.Rates(r.Context(), preset, models)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "缓存命中率暂时无法更新。")
		return
	}
	writeJSON(w, http.StatusOK, data)
}
