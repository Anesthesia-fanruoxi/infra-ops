package k8s

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type vmSample struct {
	Metric map[string]string
	Value  []json.RawMessage
}

// instant 执行 VictoriaMetrics/MetricsQL 即时查询。
// 查询错误会保留 VictoriaMetrics 返回的具体原因，供界面展示可读诊断。
func (v connection) instant(ctx context.Context, path, query string) ([]vmSample, error) {
	q := url.Values{"query": {query}, "timeout": {"10s"}}
	b, err := v.monitorRequest(ctx, strings.TrimSuffix(path, "_range")+"?"+q.Encode(), monitorStage(query))
	if err != nil {
		return nil, err
	}
	var reply struct {
		Status    string
		Error     string
		ErrorType string
		Data      struct{ Result []vmSample }
	}
	if json.Unmarshal(b, &reply) != nil {
		return nil, fmt.Errorf("监控查询响应无效")
	}
	if reply.Status != "success" {
		return nil, fmt.Errorf("%s", queryErrorText(reply.Error))
	}
	if reply.Data.Result == nil {
		return nil, fmt.Errorf("监控查询未返回有效结果")
	}
	return reply.Data.Result, nil
}

func queryErrorText(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return "监控查询失败，请稍后重试"
	}
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "parse error") || strings.Contains(lower, "unexpected") || strings.Contains(lower, "syntax") {
		return "PromQL 表达式语法错误：" + msg
	}
	if strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline") {
		return "监控查询超时（VictoriaMetrics 返回），请稍后重试"
	}
	if strings.Contains(lower, "not found") || strings.Contains(lower, "unknown function") {
		return "指标或函数不存在：" + msg
	}
	return "监控查询失败：" + msg
}

func (s vmSample) value() (float64, bool) {
	if len(s.Value) != 2 {
		return 0, false
	}
	var raw string
	if json.Unmarshal(s.Value[1], &raw) != nil {
		return 0, false
	}
	n, err := strconv.ParseFloat(raw, 64)
	if err != nil || n != n || n > 1e300 || n < -1e300 {
		return 0, false
	}
	return n, true
}

func (s vmSample) number() float64 {
	if n, ok := s.value(); ok {
		return n
	}
	return 0
}

type vmPoint struct {
	Metric map[string]string
	Value  float64
	Valid  bool
}

type vmRangeSeries struct {
	Metric map[string]string `json:"metric"`
	Values [][]any           `json:"values"`
}

// vmInstant 返回已解析数值的即时样本；非有限值会被标记为无效而不是伪装成 0。
func (v connection) vmInstant(ctx context.Context, proxy, query string) ([]vmPoint, error) {
	samples, err := v.instant(ctx, proxy, query)
	if err != nil {
		return nil, err
	}
	points := make([]vmPoint, 0, len(samples))
	for _, s := range samples {
		value, ok := s.value()
		points = append(points, vmPoint{Metric: s.Metric, Value: value, Valid: ok})
	}
	return points, nil
}

func (v connection) vmRange(ctx context.Context, proxy, query string, start, end, step int64) ([]vmRangeSeries, error) {
	q := url.Values{
		"query":   {query},
		"start":   {strconv.FormatInt(start, 10)},
		"end":     {strconv.FormatInt(end, 10)},
		"step":    {strconv.FormatInt(step, 10)},
		"timeout": {"12s"},
	}
	b, err := v.monitorRequest(ctx, proxy+"?"+q.Encode(), "历史趋势")
	if err != nil {
		return nil, err
	}
	var reply struct {
		Status    string
		Error     string
		ErrorType string
		Data      struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Values [][]any           `json:"values"`
			} `json:"result"`
		}
	}
	if json.Unmarshal(b, &reply) != nil {
		return nil, fmt.Errorf("监控时序响应无效")
	}
	if reply.Status != "success" {
		return nil, fmt.Errorf("%s", queryErrorText(reply.Error))
	}
	if reply.Data.Result == nil {
		return nil, fmt.Errorf("监控时序查询未返回有效结果")
	}
	out := make([]vmRangeSeries, 0, len(reply.Data.Result))
	for _, series := range reply.Data.Result {
		values := make([][]any, 0, len(series.Values))
		for _, pair := range series.Values {
			if len(pair) != 2 {
				continue
			}
			ts, ok := toFloat(pair[0])
			if !ok {
				continue
			}
			val, ok := toFloat(pair[1])
			if !ok {
				continue
			}
			values = append(values, []any{ts, val})
		}
		out = append(out, vmRangeSeries{Metric: series.Metric, Values: values})
	}
	return out, nil
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		if x != x || x > 1e300 || x < -1e300 {
			return 0, false
		}
		return x, true
	case string:
		f, err := strconv.ParseFloat(x, 64)
		if err != nil || f != f || f > 1e300 || f < -1e300 {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

// rangeWindow 计算趋势查询的时间范围与采样步长，自动按时间跨度调整。
func rangeWindow(minutesParam, startParam, endParam string, now time.Time) (start, end, step, minutes int64, err error) {
	minutes = 60
	if minutesParam != "" {
		minutes, err = strconv.ParseInt(minutesParam, 10, 64)
		if err != nil || minutes <= 0 || minutes > 30*24*60 {
			return 0, 0, 0, 0, fmt.Errorf("监控查询时间范围无效")
		}
	}
	end = now.Unix()
	if endParam != "" {
		end, err = strconv.ParseInt(endParam, 10, 64)
		if err != nil || end <= 0 {
			return 0, 0, 0, 0, fmt.Errorf("结束时间无效")
		}
	}
	if startParam != "" {
		start, err = strconv.ParseInt(startParam, 10, 64)
		if err != nil || start <= 0 {
			return 0, 0, 0, 0, fmt.Errorf("开始时间无效")
		}
	} else {
		start = end - minutes*60
	}
	if start >= end {
		return 0, 0, 0, 0, fmt.Errorf("开始时间必须早于结束时间")
	}
	span := end - start
	if span > 31*24*3600 {
		return 0, 0, 0, 0, fmt.Errorf("自定义时间范围不能超过 31 天")
	}
	minutes = (span + 59) / 60
	step = chooseStep(span)
	return start, end, step, minutes, nil
}

func chooseStep(span int64) int64 {
	switch {
	case span <= 15*60:
		return 15
	case span <= 60*60:
		return 30
	case span <= 6*3600:
		return 60
	case span <= 12*3600:
		return 120
	case span <= 24*3600:
		return 300
	case span <= 3*24*3600:
		return 600
	case span <= 7*24*3600:
		return 1200
	default:
		return 1800
	}
}

func monitorStage(q string) string {
	switch {
	case q == "up":
		return "采集目标"
	case strings.Contains(q, `"probe"`):
		return "全局探针"
	case strings.Contains(q, `"pvcInfo"`):
		return "资源与存储"
	case strings.Contains(q, `"lastExit"`):
		return "Pod 用量"
	default:
		return "实时指标"
	}
}

// Record the last observed transport milestone. A slow first byte cannot
// distinguish API proxy latency from upstream service execution time.
func (v connection) monitorRequest(ctx context.Context, path, stage string) ([]byte, error) {
	start := time.Now()
	var phase atomic.Int32
	labels := []string{"建立连接", "DNS 解析", "TCP 连接", "TLS 握手", "发送请求", "等待代理响应", "读取响应"}
	trace := &httptrace.ClientTrace{
		DNSStart:          func(httptrace.DNSStartInfo) { phase.Store(1) },
		ConnectStart:      func(string, string) { phase.Store(2) },
		TLSHandshakeStart: func() { phase.Store(3) },
		TLSHandshakeDone: func(_ tls.ConnectionState, e error) {
			if e == nil {
				phase.Store(4)
			}
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				phase.Store(5)
			}
		},
		GotFirstResponseByte: func() { phase.Store(6) },
	}
	b, err := v.request(httptrace.WithClientTrace(ctx, trace), path, "")
	elapsed := time.Since(start)
	if errors.Is(err, context.Canceled) {
		return nil, context.Canceled
	}
	step := labels[phase.Load()]
	var ne net.Error
	gatewayTimeout := errors.Is(err, apiStatus(504))
	timedOut := gatewayTimeout || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
	if err != nil || elapsed >= 2*time.Second {
		log.Printf("monitor proxy stage=%s phase=%s ms=%d timeout=%t parentDeadline=%t errorType=%T", stage, step, elapsed.Milliseconds(), timedOut, errors.Is(ctx.Err(), context.DeadlineExceeded), err)
	}
	if gatewayTimeout {
		return nil, fmt.Errorf("%s超时（代理返回 HTTP 504，%.1f 秒）", stage, elapsed.Seconds())
	}
	if timedOut {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%s超时（页面查询时限已到，%s）", stage, step)
		}
		return nil, fmt.Errorf("%s超时（%s，%.1f 秒）", stage, step, elapsed.Seconds())
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return nil, fmt.Errorf("%s失败（%s）：%w", stage, step, ue.Err)
	}
	return b, err
}
