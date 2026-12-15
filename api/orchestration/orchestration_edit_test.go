package orchestration

import "testing"

// 二次编辑的底线：已执行步骤的主机只能加、不能减。
func TestHostsCover(t *testing.T) {
	if !hostsCover([]int64{1, 2, 3}, []int64{1, 3}) {
		t.Fatal("新增主机后应覆盖原有主机")
	}
	if hostsCover([]int64{1, 2}, []int64{1, 3}) {
		t.Fatal("移除已有主机必须判定为不覆盖")
	}
	if !hostsCover(nil, nil) {
		t.Fatal("两边都为空应视为覆盖")
	}
	if hostsCover(nil, []int64{1}) {
		t.Fatal("步骤里已有主机不能全部删掉")
	}
	// 顺序无关：前端可能按选择顺序提交
	if !hostsCover([]int64{3, 1, 2}, []int64{2, 3}) {
		t.Fatal("主机集合比较不应受顺序影响")
	}
}

func TestSameStringMap(t *testing.T) {
	if !sameStringMap(nil, map[string]string{}) {
		t.Fatal("nil 与空表应视为相同")
	}
	if !sameStringMap(map[string]string{"a": "1"}, map[string]string{"a": "1"}) {
		t.Fatal("相同内容应判定相等")
	}
	if sameStringMap(map[string]string{"a": "1"}, map[string]string{"a": "2"}) {
		t.Fatal("变量值不同必须判定不等（已完成主机的变量不可改）")
	}
	if sameStringMap(map[string]string{"a": "1"}, map[string]string{"a": "1", "b": ""}) {
		t.Fatal("多出键也必须判定不等")
	}
}
