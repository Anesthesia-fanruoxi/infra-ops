package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

const probeBase = "/api/v1/namespaces/" + monitorNS

func (v connection) prepareMonitorNamespace(ctx context.Context, opts monitorApplyOptions) error {
	opts.Preview = true
	rows, err := v.applyMonitorSuite(ctx, opts)
	if err != nil {
		return err
	}
	if !hasPendingMonitorRows(rows) {
		return nil
	}
	ns := monitorResourcesWithExpansion(opts.StorageClass, opts.ClusterName, opts.ExpandMax)[0]
	if ns.body["kind"] != "Namespace" {
		return errors.New("命名空间清单异常")
	}
	if _, err = v.postProbe(ctx, ns.path, mustJSON(ns.body)); err != nil && !errors.Is(err, apiStatus(409)) {
		return fmt.Errorf("创建专用命名空间失败：%w", err)
	}
	rows, err = v.applyMonitorSuite(ctx, opts)
	if err != nil {
		return err
	}
	if hasPendingMonitorRows(rows) {
		return errors.New("专用命名空间暂不可用，请稍后重试")
	}
	return nil
}

func hasPendingMonitorRows(rows []string) bool {
	for _, row := range rows {
		if strings.HasPrefix(row, "待创建 · ") {
			return true
		}
	}
	return false
}

func (v connection) postProbe(ctx context.Context, path, body string) ([]byte, error) {
	stream, err := v.openMethod(ctx, "POST", path, body)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	return io.ReadAll(io.LimitReader(stream, 4<<20))
}
