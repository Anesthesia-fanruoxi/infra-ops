package k8s

import (
	"encoding/json"
	"math"

	"k8s.io/apimachinery/pkg/api/resource"
)

// monitorPressureReport estimates existing Pod requests/limits against schedulable Linux nodes
// and adds the monitoring suite's own requests. It is advisory: list failures degrade to unknown.
func monitorPressureReport(nodesRaw, podsRaw []byte, podErr string, suitePods int) object {
	warnings := []string{}
	pressure := object{
		"available": false,
		"nodes":     0,
		"suitePods": suitePods,
		"cpu":       object{"allocatableMilli": 0.0, "requestMilli": 0.0, "limitMilli": 0.0, "requestPct": 0.0, "limitPct": 0.0},
		"memory":    object{"allocatableBytes": 0.0, "requestBytes": 0.0, "limitBytes": 0.0, "requestPct": 0.0, "limitPct": 0.0},
		"suite":     object{"pods": suitePods, "cpuMilli": float64(suitePods) * 50, "memoryBytes": float64(suitePods) * 64 * 1024 * 1024, "cpuPct": 0.0, "memoryPct": 0.0},
		"projected": object{"cpuRequestPct": 0.0, "memoryRequestPct": 0.0},
		"status":    "unknown",
		"warnings":  warnings,
	}

	linuxSched := 0
	cpuAllocMilli, memAllocBytes := 0.0, 0.0
	var nodeList struct{ Items []object }
	if json.Unmarshal(nodesRaw, &nodeList) != nil {
		warnings = append(warnings, "无法解析节点容量，资源压力评估不可用")
		pressure["warnings"] = warnings
		return pressure
	}
	for _, node := range nodeList.Items {
		meta := obj(node["metadata"])
		if obj(meta["labels"])["kubernetes.io/os"] != "linux" || meta["deletionTimestamp"] != nil {
			continue
		}
		ready := false
		for _, condition := range arr(obj(node["status"])["conditions"]) {
			if c := obj(condition); c["type"] == "Ready" && c["status"] == "True" {
				ready = true
				break
			}
		}
		if !ready || obj(node["spec"])["unschedulable"] == true {
			continue
		}
		alloc := obj(obj(node["status"])["allocatable"])
		if len(alloc) == 0 {
			alloc = obj(obj(node["status"])["capacity"])
		}
		cpuAllocMilli += parseQuantityMilli(str(alloc["cpu"]))
		memAllocBytes += parseQuantityBytes(str(alloc["memory"]))
		linuxSched++
	}
	pressure["nodes"] = linuxSched
	cpu := obj(pressure["cpu"])
	mem := obj(pressure["memory"])
	suite := obj(pressure["suite"])
	cpu["allocatableMilli"], mem["allocatableBytes"] = cpuAllocMilli, memAllocBytes
	pressure["cpu"], pressure["memory"] = cpu, mem

	if linuxSched == 0 || cpuAllocMilli <= 0 || memAllocBytes <= 0 {
		warnings = append(warnings, "没有可用于评估容量的 Linux 可调度节点")
		pressure["warnings"] = warnings
		return pressure
	}

	available := true
	if podErr != "" {
		available = false
		warnings = append(warnings, "Pod 资源清单读取失败，仅展示节点容量与套件预计占用："+podErr)
	} else {
		var podList struct{ Items []object }
		if json.Unmarshal(podsRaw, &podList) != nil {
			available = false
			warnings = append(warnings, "无法解析 Pod 资源请求，容量评估已降级")
		} else {
			cpuReq, cpuLimit, memReq, memLimit := 0.0, 0.0, 0.0, 0.0
			for _, pod := range podList.Items {
				phase := str(obj(pod["status"])["phase"])
				if phase == "Succeeded" || phase == "Failed" {
					continue
				}
				spec := obj(pod["spec"])
				reqCPU, reqMem := podResourceTotals(spec, "requests")
				limCPU, limMem := podResourceTotals(spec, "limits")
				cpuReq += reqCPU
				cpuLimit += limCPU
				memReq += reqMem
				memLimit += limMem
			}
			cpu["requestMilli"], cpu["limitMilli"] = cpuReq, cpuLimit
			mem["requestBytes"], mem["limitBytes"] = memReq, memLimit
			pressure["cpu"], pressure["memory"] = cpu, mem
		}
	}

	ratio := func(part, total float64) float64 {
		if total <= 0 {
			return 0
		}
		return math.Round(part/total*1000) / 10
	}
	suiteCPU := float64(suitePods) * 50
	suiteMem := float64(suitePods) * 64 * 1024 * 1024
	cpuReq, _ := cpu["requestMilli"].(float64)
	cpuLimit, _ := cpu["limitMilli"].(float64)
	memReq, _ := mem["requestBytes"].(float64)
	memLimit, _ := mem["limitBytes"].(float64)
	cpu["requestPct"], cpu["limitPct"] = ratio(cpuReq, cpuAllocMilli), ratio(cpuLimit, cpuAllocMilli)
	mem["requestPct"], mem["limitPct"] = ratio(memReq, memAllocBytes), ratio(memLimit, memAllocBytes)
	suite["cpuMilli"], suite["memoryBytes"] = suiteCPU, suiteMem
	suite["cpuPct"], suite["memoryPct"] = ratio(suiteCPU, cpuAllocMilli), ratio(suiteMem, memAllocBytes)
	projectedCPU, projectedMem := ratio(cpuReq+suiteCPU, cpuAllocMilli), ratio(memReq+suiteMem, memAllocBytes)
	pressure["cpu"], pressure["memory"], pressure["suite"] = cpu, mem, suite
	pressure["projected"] = object{"cpuRequestPct": projectedCPU, "memoryRequestPct": projectedMem}
	pressure["available"] = available
	pressure["warnings"] = warnings
	if !available {
		return pressure
	}
	peak := math.Max(projectedCPU, projectedMem)
	switch {
	case peak > 90:
		pressure["status"] = "bad"
	case peak > 70:
		pressure["status"] = "warn"
	default:
		pressure["status"] = "ok"
	}
	return pressure
}

func podResourceTotals(spec object, section string) (cpuMilli, memoryBytes float64) {
	sumCPU, sumMem := 0.0, 0.0
	for _, c := range arr(spec["containers"]) {
		res := obj(obj(c)["resources"])
		rl := obj(res[section])
		sumCPU += parseQuantityMilli(str(rl["cpu"]))
		sumMem += parseQuantityBytes(str(rl["memory"]))
	}
	initCPU, initMem := 0.0, 0.0
	for _, c := range arr(spec["initContainers"]) {
		res := obj(obj(c)["resources"])
		rl := obj(res[section])
		initCPU = math.Max(initCPU, parseQuantityMilli(str(rl["cpu"])))
		initMem = math.Max(initMem, parseQuantityBytes(str(rl["memory"])))
	}
	overhead := obj(spec["overhead"])
	return math.Max(sumCPU, initCPU) + parseQuantityMilli(str(overhead["cpu"])),
		math.Max(sumMem, initMem) + parseQuantityBytes(str(overhead["memory"]))
}

func parseQuantityMilli(text string) float64 {
	if text == "" {
		return 0
	}
	q, err := resource.ParseQuantity(text)
	if err != nil {
		return 0
	}
	return float64(q.MilliValue())
}
