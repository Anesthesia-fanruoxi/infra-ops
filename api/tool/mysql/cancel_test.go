package mysql

import (
	"context"
	"testing"
)

// TestQueryCancelRegistry 「取消」登记表的语义：
// 登记后可取消；收尾后不再命中；同连接被并发覆盖时旧凭据收尾不误删新登记。
func TestQueryCancelRegistry(t *testing.T) {
	r := newQueryCancelRegistry()

	// 登记 → 取消：ctx 当场被取消
	ctx1, cancel1 := context.WithCancel(context.Background())
	t1 := r.register(1, cancel1)
	if !r.cancel(1) {
		t.Fatal("登记后应可取消")
	}
	select {
	case <-ctx1.Done():
	default:
		t.Fatal("cancel 后 ctx 应已取消")
	}

	// 收尾后：没有在执行，取消不命中；重复收尾幂等
	r.finish(1, t1)
	if r.cancel(1) {
		t.Fatal("收尾后不应再命中")
	}
	r.finish(1, t1)

	// 覆盖场景：同连接先后两条，旧凭据收尾不能误删新登记
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	ctx3, cancel3 := context.WithCancel(context.Background())
	defer cancel3()
	t2 := r.register(1, cancel2)
	r.register(1, cancel3)
	r.finish(1, t2)
	if !r.cancel(1) {
		t.Fatal("新登记被旧凭据误删")
	}
	select {
	case <-ctx3.Done():
	default:
		t.Fatal("取消应落在新登记上")
	}
	select {
	case <-ctx2.Done():
		t.Fatal("旧登记不应被取消")
	default:
	}
}

// TestQueryCancelAbort 「取消」要先在服务端 KILL QUERY 再取消本地 ctx；
// 没有挂上 kill（还没拿到 thread id）时只是取消 ctx。
func TestQueryCancelAbort(t *testing.T) {
	r := newQueryCancelRegistry()
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	t1 := r.register(2, cancel1)

	killed := 0
	r.attachKiller(2, t1, func() error { killed++; return nil })
	if !r.cancel(2) {
		t.Fatal("挂上 kill 后应可取消")
	}
	if killed != 1 {
		t.Fatalf("应先发一次服务端 KILL，实际 %d 次", killed)
	}
	select {
	case <-ctx1.Done():
	default:
		t.Fatal("KILL 之后本地 ctx 也应取消")
	}

	// kill 失败不能阻塞本地取消
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	r.register(3, cancel2)
	if !r.cancel(3) {
		t.Fatal("未挂 kill 也应可取消")
	}
	select {
	case <-ctx2.Done():
	default:
		t.Fatal("未挂 kill 时应收尾为本地取消")
	}

	// 旧凭据不能把 kill 挂到新登记上
	ctx3, cancel3 := context.WithCancel(context.Background())
	defer cancel3()
	ctx4, cancel4 := context.WithCancel(context.Background())
	defer cancel4()
	old := r.register(4, cancel3)
	r.register(4, cancel4)
	attached := 0
	r.attachKiller(4, old, func() error { attached++; return nil })
	r.cancel(4)
	if attached != 0 {
		t.Fatal("旧凭据不应给新登记挂 kill")
	}
	if ctx3.Err() != nil {
		t.Fatal("旧登记不应被取消")
	}
	select {
	case <-ctx4.Done():
	default:
		t.Fatal("取消应落在新登记上")
	}
}
