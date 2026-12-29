package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"time"
	"unicode/utf8"

	"gpt-load-monitor/internal/jsondoc"
	"gpt-load-monitor/internal/period"
)

//go:generate go test -tags browser -run ^TestWebContract$ -count=1 -update-web-contract

func (a *app) handler(serviceCtx context.Context) http.Handler {
	assets, err := fs.Sub(web, "web/assets")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", a.viewer.index)
	mux.HandleFunc("POST /login", a.viewer.login)
	mux.HandleFunc("POST /logout", a.viewer.logout)
	for pattern, handler := range a.apiRoutes(serviceCtx) {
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
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.FileServerFS(assets)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	return securityHeaders(http.NewCrossOriginProtection().Handler(mux))
}

// Register all dashboard API operations here. The HTTP boundary and the
// access matrix tests each traverse this table, including future routes.
func (a *app) apiRoutes(serviceCtx context.Context) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"GET /api/dashboard":           a.dashboard,
		"GET /api/model-cache-rates":   a.modelCacheRates,
		"PUT /api/fast-mode":           policyHandler(a.subscriptions.UpdateFastMode),
		"PUT /api/reset-credit-policy": policyHandler(a.resetCredits.Update),
		"GET /api/model-detect":        a.getModelDetect,
		"PUT /api/model-detect/config": policyHandler(a.updateModelDetectConfig),
		// Accepted jobs outlive the HTTP response, but stop with the service.
		"POST /api/model-detect/run": func(w http.ResponseWriter, _ *http.Request) {
			a.runModelDetect(serviceCtx, w)
		},
	}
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
func policyHandler[Input, Output any](update func(context.Context, Input) (Output, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input Input
		if err := jsondoc.ReadStrict(http.MaxBytesReader(w, r.Body, 4096), &input); err != nil {
			writeError(w, http.StatusBadRequest, "配置请求格式无效。")
			return
		}
		result, err := update(r.Context(), input)
		if err != nil {
			code := http.StatusBadRequest
			var failure policySaveError
			if errors.As(err, &failure) {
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

type modelDetectResponse struct {
	ModelDetect modelDetectStatus `json:"model_detect"`
}

func (a *app) getModelDetect(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.modelDetect.Status())
}

func (a *app) updateModelDetectConfig(_ context.Context, input modelDetectConfigInput) (modelDetectResponse, error) {
	status, err := a.modelDetect.SaveConfig(input)
	return modelDetectResponse{status}, err
}

func (a *app) runModelDetect(ctx context.Context, w http.ResponseWriter) {
	status, err := a.modelDetect.StartManualRun(ctx)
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

const (
	maxCacheModels     = 10
	maxCacheModelBytes = 255
)

// The browser uses the same Unicode categories before batching. Reject
// controls anywhere and separators only at either end of the model name.
var invalidCacheModel = regexp.MustCompile(`^$|^\p{Z}|\p{Z}$|\p{Cc}`)

func (a *app) modelCacheRates(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	preset, ok := period.Parse(query.Get("range"))
	models := query["model"]
	if err != nil || !ok || len(query["range"]) != 1 || len(models) == 0 || len(models) > maxCacheModels {
		writeError(w, http.StatusBadRequest, "请选择有效的统计时间范围和模型。")
		return
	}
	for _, model := range models {
		if len(model) > maxCacheModelBytes || !utf8.ValidString(model) || invalidCacheModel.MatchString(model) {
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
