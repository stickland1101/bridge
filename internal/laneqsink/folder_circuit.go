package laneqsink

import (
	"os"
	"slices"
	"strconv"
	"strings"
)

// plan-d10d1a89 P0-folder熔断解耦: 熔断 folder(默认 91 colab-lab / 30 newapi
// 全死期)禁直派, 改 folder74 容器 + workdir=/work/<项目> 显式解耦——
// folder 只是 codeg 容器, 项目身份由 workdir 绑定。env
// BRIDGE_FOLDER_CIRCUIT_OPEN 逗号列熔断集, "off"/"none" 解除; 未设=默认
// {91,30}; 非法值 fail-closed 回默认, 永不因配置写错放行熔断 folder。
const fallbackFolderID = 74

var defaultOpenFolders = [...]int{91, 30}

// openCircuitList is the single parse of the circuit env; guard and the
// exported view both derive from it so they can never disagree.
func openCircuitList() []int {
	raw := strings.TrimSpace(os.Getenv("BRIDGE_FOLDER_CIRCUIT_OPEN"))
	switch raw {
	case "":
		return defaultOpenFolders[:]
	case "off", "none":
		return nil
	}
	var out []int
	for _, part := range strings.Split(raw, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n <= 0 {
			return defaultOpenFolders[:]
		}
		out = append(out, n)
	}
	return out
}

func OpenCircuitFolders() map[int]bool {
	out := map[int]bool{}
	for _, id := range openCircuitList() {
		out[id] = true
	}
	return out
}

// guardFolderID reroutes an open-circuit folder to the fallback container;
// project/workdir binding is untouched.
func guardFolderID(folderID int) int {
	if slices.Contains(openCircuitList(), folderID) {
		return fallbackFolderID
	}
	return folderID
}
