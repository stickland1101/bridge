package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/versiondrift"
)

// cmdVersion implements `bridge version`, `bridge --version`, and
// `bridge -v`. `bridge version drift ...` is the read-only drift report.
func cmdVersion(args []string) {
	if len(args) > 0 && args[0] == "drift" {
		os.Exit(runVersionDrift(args[1:], os.Stdout, os.Stderr))
	}
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "输出 JSON（version + sha256）")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return
		}
		os.Exit(2)
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "bridge version: 不认识的参数: %v\n", fs.Args())
		os.Exit(2)
	}
	info := versiondrift.SelfInfo("bridge", Version)
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(info)
		return
	}
	fmt.Println(versiondrift.FormatLine(info.Component, info.Version, info.SHA256))
}

func defaultHomePath(parts ...string) string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		home = strings.TrimSpace(os.Getenv("HOME"))
	}
	if home == "" {
		return "~/" + filepath.Join(parts...)
	}
	return filepath.Join(append([]string{home}, parts...)...)
}

func defaultACPRemotePath() string {
	if p := strings.TrimSpace(os.Getenv("BRIDGE_ACP_REMOTE_BIN")); p != "" {
		return p
	}
	if p, err := exec.LookPath("acp-remote"); err == nil && p != "" {
		return p
	}
	return defaultHomePath(".local", "bin", "acp-remote")
}

func defaultLeaseBinPath() string {
	if p := strings.TrimSpace(os.Getenv("BRIDGE_LEASE_BIN")); p != "" {
		return p
	}
	return "/opt/bridge-bin/bridge"
}

func defaultLocalBinPath() string {
	if p := strings.TrimSpace(os.Getenv("BRIDGE_LOCAL_BIN_PATH")); p != "" {
		return p
	}
	return defaultHomePath(".local", "bin", "bridge")
}

var localDriftCache struct {
	sync.Mutex
	at     time.Time
	report *versiondrift.Report
}

// localVersionDriftReport is the dash/health hook (interface only, no UI
// redesign): it probes the four local component copies including the fourth
// ~/.local/bin/bridge, with a 30s cache so a dashboard refresh never hashes
// and execs the binaries on every tick.
func localVersionDriftReport() *versiondrift.Report {
	localDriftCache.Lock()
	defer localDriftCache.Unlock()
	if localDriftCache.report != nil && time.Since(localDriftCache.at) < 30*time.Second {
		return localDriftCache.report
	}
	self := versiondrift.SelfInfo("bridge", Version)
	ref := &versiondrift.ReferenceInfo{Version: Version, SHA256: self.SHA256, Path: self.Path}
	exp := versiondrift.Expectation{Version: Version}
	components := map[string]versiondrift.Component{
		versiondrift.ComponentBridgeImage: versiondrift.Check(versiondrift.Spec{
			Name: versiondrift.ComponentBridgeImage, Path: self.Path,
			Label: "bridge image", Expected: exp,
		}),
		versiondrift.ComponentACPRemote: versiondrift.Check(versiondrift.Spec{
			Name: versiondrift.ComponentACPRemote, Path: defaultACPRemotePath(),
			Label: "acp-remote", Expected: exp,
		}),
		versiondrift.ComponentLeaseBin: versiondrift.Check(versiondrift.Spec{
			Name: versiondrift.ComponentLeaseBin, Path: defaultLeaseBinPath(),
			Label: "/opt/bridge-bin/bridge", Expected: exp,
		}),
		versiondrift.ComponentLocalBin: versiondrift.Check(versiondrift.Spec{
			Name: versiondrift.ComponentLocalBin, Path: defaultLocalBinPath(),
			Label: "~/.local/bin/bridge", Expected: exp,
		}),
		versiondrift.ComponentColabHarness: versiondrift.Check(versiondrift.Spec{
			Name: versiondrift.ComponentColabHarness, Label: "colab harness",
		}),
	}
	report := versiondrift.NewReport(time.Now(), Version, ref, components)
	localDriftCache.report = &report
	localDriftCache.at = time.Now()
	return localDriftCache.report
}

// runVersionDrift produces the drift report and returns the process exit code:
// 0 only when every observed component matches its target; 1 on drift or
// UNKNOWN; 2 on usage/manifest errors.
func runVersionDrift(args []string, stdout, stderr *os.File) int {
	fs := flag.NewFlagSet("version drift", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jsonOut := fs.Bool("json", false, "输出 JSON 报告")
	manifestPath := fs.String("manifest", "", "共享 manifest JSON（只读 components 目标；schema 由 A 路维护）")
	refPath := fs.String("reference", "", "参考二进制路径（默认当前 bridge 自身）")
	bridgeImage := fs.String("bridge-image", "", "容器/当前 bridge 二进制路径（默认当前可执行文件）")
	acpRemote := fs.String("acp-remote", "", "acp-remote 二进制路径（默认 PATH 或 ~/.local/bin/acp-remote）")
	leaseBin := fs.String("lease-bin", "", "租约卷 bridge 路径（默认 /opt/bridge-bin/bridge）")
	localBin := fs.String("local-bin", "", "第四份 ~/.local/bin/bridge 路径（默认 $HOME/.local/bin/bridge）")
	colabVersion := fs.String("colab-version", "", "已采集的 colab harness 版本（可选）")
	colabSHA := fs.String("colab-sha256", "", "已采集的 colab harness sha256（可选）")
	expectVersion := fs.String("expect-version", "", "全局目标版本（默认取 reference）")
	expectSHA := fs.String("expect-sha256", "", "全局目标 sha256（显式给出时校验）")
	releaseID := fs.String("release-id", "", "报告中的 release_id（默认取 manifest/reference）")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "bridge version drift: 不认识的参数: %v\n", fs.Args())
		return 2
	}

	self := versiondrift.SelfInfo("bridge", Version)
	refVersion := strings.TrimSpace(Version)
	refSHA := self.SHA256
	refOutPath := self.Path
	if strings.TrimSpace(*refPath) != "" {
		ref := versiondrift.ProbeBinary(*refPath)
		if ref.Status == versiondrift.StatusUnknown && ref.Version == "" {
			fmt.Fprintf(stderr, "bridge version drift: 参考二进制 %s 无法报告可用版本: %s\n", *refPath, ref.Message)
			return 2
		}
		refVersion = ref.Version
		refSHA = ref.SHA256
		refOutPath = *refPath
	}
	if strings.TrimSpace(*expectVersion) != "" {
		refVersion = strings.TrimSpace(*expectVersion)
	}
	if strings.TrimSpace(*expectSHA) != "" {
		refSHA = strings.TrimSpace(*expectSHA)
	}
	refOut := &versiondrift.ReferenceInfo{Version: refVersion, SHA256: refSHA, Path: refOutPath}

	manifestRelease := ""
	manifestExpects := map[string]versiondrift.Expectation{}
	if strings.TrimSpace(*manifestPath) != "" {
		rel, expects, err := versiondrift.ManifestExpectations(*manifestPath)
		if err != nil {
			fmt.Fprintf(stderr, "bridge version drift: %v\n", err)
			return 2
		}
		manifestRelease = rel
		manifestExpects = expects
	}
	if strings.TrimSpace(*releaseID) == "" {
		if manifestRelease != "" {
			*releaseID = manifestRelease
		} else {
			*releaseID = refVersion
		}
	}

	if strings.TrimSpace(*bridgeImage) == "" {
		*bridgeImage = self.Path
	}
	if strings.TrimSpace(*acpRemote) == "" {
		*acpRemote = defaultACPRemotePath()
	}
	if strings.TrimSpace(*leaseBin) == "" {
		*leaseBin = defaultLeaseBinPath()
	}
	if strings.TrimSpace(*localBin) == "" {
		*localBin = defaultLocalBinPath()
	}

	// 默认按版本比较；sha256 仅在 manifest 或显式 --expect-sha256 给出时
	// 作为硬约束（同版本不同字节同样会报 sha_mismatch）。
	explicitSHA := strings.TrimSpace(*expectSHA) != ""
	baseExpect := func() versiondrift.Expectation {
		e := versiondrift.Expectation{Version: refVersion}
		if explicitSHA {
			e.SHA256 = refSHA
		}
		return e
	}
	expectFor := func(name string) versiondrift.Expectation {
		e := baseExpect()
		if me, ok := manifestExpects[name]; ok {
			if me.Version != "" {
				e.Version = me.Version
			}
			if me.SHA256 != "" {
				e.SHA256 = me.SHA256
			}
		}
		return e
	}

	components := map[string]versiondrift.Component{}
	components[versiondrift.ComponentBridgeImage] = versiondrift.Check(versiondrift.Spec{
		Name:     versiondrift.ComponentBridgeImage,
		Path:     *bridgeImage,
		Label:    "bridge image",
		Expected: expectFor(versiondrift.ComponentBridgeImage),
	})
	components[versiondrift.ComponentACPRemote] = versiondrift.Check(versiondrift.Spec{
		Name:     versiondrift.ComponentACPRemote,
		Path:     *acpRemote,
		Label:    "acp-remote",
		Expected: expectFor(versiondrift.ComponentACPRemote),
	})
	components[versiondrift.ComponentLeaseBin] = versiondrift.Check(versiondrift.Spec{
		Name:     versiondrift.ComponentLeaseBin,
		Path:     *leaseBin,
		Label:    "/opt/bridge-bin/bridge",
		Expected: expectFor(versiondrift.ComponentLeaseBin),
	})
	components[versiondrift.ComponentLocalBin] = versiondrift.Check(versiondrift.Spec{
		Name:     versiondrift.ComponentLocalBin,
		Path:     *localBin,
		Label:    "~/.local/bin/bridge",
		Expected: expectFor(versiondrift.ComponentLocalBin),
	})

	// colab_harness has its own release cadence: only compare when a manifest
	// or explicit expectation gives a target. Otherwise record what was
	// observed without pretending it matches bridge's commit.
	colabExp := versiondrift.Expectation{}
	if me, ok := manifestExpects[versiondrift.ComponentColabHarness]; ok {
		colabExp = me
	}
	if strings.TrimSpace(*expectVersion) != "" && colabExp.Version == "" {
		colabExp.Version = strings.TrimSpace(*expectVersion)
	}
	if strings.TrimSpace(*expectSHA) != "" && colabExp.SHA256 == "" {
		colabExp.SHA256 = strings.TrimSpace(*expectSHA)
	}
	colabObserved := strings.TrimSpace(*colabVersion) != "" || strings.TrimSpace(*colabSHA) != ""
	if colabObserved {
		components[versiondrift.ComponentColabHarness] = versiondrift.Check(versiondrift.Spec{
			Name:        versiondrift.ComponentColabHarness,
			Label:       "colab harness",
			Reported:    *colabVersion,
			ReportedSHA: *colabSHA,
			Expected:    colabExp,
		})
	} else {
		components[versiondrift.ComponentColabHarness] = versiondrift.Check(versiondrift.Spec{
			Name:  versiondrift.ComponentColabHarness,
			Label: "colab harness",
		})
	}

	report := versiondrift.NewReport(time.Time{}, *releaseID, refOut, components)
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(stderr, "bridge version drift: 编码报告失败: %v\n", err)
			return 2
		}
	} else {
		fmt.Fprint(stdout, versiondrift.RenderText(report))
	}
	if !report.OK {
		return 1
	}
	return 0
}
