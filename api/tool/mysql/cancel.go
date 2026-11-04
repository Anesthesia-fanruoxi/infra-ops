// cancel.go 正在执行的 SQL 的取消登记表：给「取消」按钮一个中断慢 SQL 的抓手。
//
// 执行请求是同步的（ctx 派生自 c.Request.Context），前端断开并不会让服务端的
// SQL 停跑（连接池里的连接还在服务端执行，只是没人收结果），所以「取消」必须
// 在服务端落地：先按 thread id 发 KILL QUERY 让 MySQL 自己把语句停下，
// 再取消本地 ctx（go-sql-driver 监听 ctx，取消时直接断开底层连接，
// 等待中的 QueryContext / ExecContext 当场返回，不用干等 socket 报错）。
//
// 每次执行按连接登记一条凭据，执行请求收尾时注销；同一连接出现并发执行时
// 后登记的生效，旧凭据收尾不会误删新登记（finish 比对同一指针）。
package mysql

import (
	"context"
	"sync"
)

// queryCancel 一次执行中的查询的取消凭据。
type queryCancel struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	// kill 服务端中断入口：拿到执行连接的 thread id 之后才能设置，之前为 nil。
	kill func() error
}

// attachKiller 记录服务端中断入口（KILL QUERY）。
func (c *queryCancel) attachKiller(fn func() error) {
	c.mu.Lock()
	c.kill = fn
	c.mu.Unlock()
}

// abort 先请 MySQL 停语句，再取消本地 ctx。
// 两步都要：KILL QUERY 让服务端真的把语句停掉（大表 ALTER 不会因为客户端断开就立刻停），
// 本地 cancel 保证挂起的调用立刻返回，界面不用再等一个网络往返。
func (c *queryCancel) abort() {
	c.mu.Lock()
	kill := c.kill
	c.mu.Unlock()
	if kill != nil {
		_ = kill() // KILL 失败（无权限 / thread 已结束）不阻塞后续 cancel
	}
	c.cancel()
}

// queryCancelRegistry 每连接至多一条在跑查询的登记表。
type queryCancelRegistry struct {
	mu sync.Mutex
	m  map[int64]*queryCancel
}

func newQueryCancelRegistry() *queryCancelRegistry {
	return &queryCancelRegistry{m: map[int64]*queryCancel{}}
}

// register 登记本次执行，返回的凭据供 finish 注销用。
func (r *queryCancelRegistry) register(connID int64, cancel context.CancelFunc) *queryCancel {
	c := &queryCancel{cancel: cancel}
	r.mu.Lock()
	r.m[connID] = c
	r.mu.Unlock()
	return c
}

// attachKiller 给仍然在册的那条凭据挂上服务端中断入口。
// 只在登记的仍是自己时才挂（避免把入口挂到别人刚登记的新执行上）。
func (r *queryCancelRegistry) attachKiller(connID int64, c *queryCancel, fn func() error) {
	r.mu.Lock()
	cur := r.m[connID] == c
	r.mu.Unlock()
	if cur {
		c.attachKiller(fn)
	}
}

// finish 执行收尾：仍是自己才清，避免把后来者的登记误删。
func (r *queryCancelRegistry) finish(connID int64, c *queryCancel) {
	r.mu.Lock()
	if r.m[connID] == c {
		delete(r.m, connID)
	}
	r.mu.Unlock()
}

// cancel 中断该连接正在执行的查询；没有在执行返回 false。
func (r *queryCancelRegistry) cancel(connID int64) bool {
	r.mu.Lock()
	c := r.m[connID]
	r.mu.Unlock()
	if c == nil {
		return false
	}
	c.abort()
	return true
}
