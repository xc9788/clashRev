// Package doctor renders a one-shot, read-only ClashRev health report for the
// terminal. It is designed to be safe to run from cron.
package doctor

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"clashrev/internal/config"
	"clashrev/internal/service"
	"clashrev/internal/store"
)

// Options controls the doctor command.
type Options struct {
	JSON    bool
	Strict  bool
	NoColor bool
	DataDir string
}

// Run executes the doctor command and returns a process exit code.
func Run(args []string, cfg config.Config, version string, stdout, stderr io.Writer) int {
	options := Options{}
	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.BoolVar(&options.JSON, "json", false, "以 JSON 输出体检报告")
	flags.BoolVar(&options.Strict, "strict", false, "有严重问题时返回非零退出码，适合 crontab")
	flags.BoolVar(&options.NoColor, "no-color", false, "禁用 ANSI 颜色")
	flags.StringVar(&options.DataDir, "data-dir", cfg.DataDir, "数据目录")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "用法: clashrev doctor [选项]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if options.DataDir != "" {
		cfg.DataDir = options.DataDir
	}
	if strings.TrimSpace(cfg.DataDir) == "" {
		fmt.Fprintln(stderr, "配置错误: 数据目录不能为空")
		return 2
	}

	st, err := store.Open(cfg.DataDir)
	if err != nil {
		fmt.Fprintln(stderr, "打开数据目录失败:", err)
		return 2
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := service.New(cfg, st, logger, version)
	if err != nil {
		fmt.Fprintln(stderr, "读取本地状态失败:", err)
		return 2
	}
	report := svc.Report()

	if options.JSON {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(report); err != nil {
			fmt.Fprintln(stderr, "输出 JSON 失败:", err)
			return 2
		}
	} else {
		p := newPalette(stdout, options.NoColor)
		render(stdout, p, report, version)
	}

	if options.Strict && (report.Score < 60 || report.Overview.Alive == 0) {
		return 1
	}
	return 0
}

type palette struct{ enabled bool }

func newPalette(w io.Writer, disabled bool) palette {
	if disabled || os.Getenv("NO_COLOR") != "" || strings.EqualFold(os.Getenv("TERM"), "dumb") {
		return palette{}
	}
	file, ok := w.(*os.File)
	if !ok {
		return palette{}
	}
	info, err := file.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return palette{}
	}
	return palette{enabled: true}
}

func (p palette) wrap(code, value string) string {
	if !p.enabled {
		return value
	}
	return "\x1b[" + code + "m" + value + "\x1b[0m"
}

func (p palette) green(value string) string { return p.wrap("32", value) }
func (p palette) amber(value string) string { return p.wrap("33", value) }
func (p palette) red(value string) string   { return p.wrap("31", value) }
func (p palette) cyan(value string) string  { return p.wrap("36", value) }
func (p palette) bold(value string) string  { return p.wrap("1", value) }
func (p palette) dim(value string) string   { return p.wrap("2", value) }

func render(w io.Writer, p palette, report service.Report, version string) {
	fmt.Fprintf(w, "%s %s\n", p.bold("ClashRev 体检报告"), p.dim("v"+version))
	fmt.Fprintf(w, "%s\n", p.dim("生成时间 "+report.GeneratedAt.Format("2006-01-02 15:04:05")))
	fmt.Fprintln(w, strings.Repeat("─", 62))

	fmt.Fprintf(w, "%s  %s\n", p.bold(fmt.Sprintf("%3d / 100", report.Score)), gradeText(p, report.Grade))
	fmt.Fprintf(w, "订阅源 %d（%d 启用）  ·  输出订阅 %d  ·  节点 %d（%d 可用）  ·  地区 %d\n",
		report.Overview.Sources, report.Overview.SourcesEnabled, report.Overview.Profiles,
		report.Overview.Nodes, report.Overview.Alive, report.Overview.Regions)
	fmt.Fprintf(w, "可用 %s   不可用 %s   未验证 %s   待检测 %s\n",
		p.green(fmt.Sprint(report.Overview.Alive)),
		p.red(fmt.Sprint(report.Overview.Dead)),
		p.amber(fmt.Sprint(report.Overview.Unverified)),
		p.dim(fmt.Sprint(report.Overview.Pending)))
	fmt.Fprintln(w)

	fmt.Fprintln(w, p.bold("机场排行榜"))
	if len(report.Sources) == 0 {
		fmt.Fprintln(w, p.dim("  暂无订阅源"))
	} else {
		fmt.Fprintf(w, "  %-3s %-5s %-18s %-9s %-9s %-8s %s\n", "#", "评分", "来源", "可用", "中位延迟", "稳定性", "7日 +/−")
		for _, source := range report.Sources {
			name := truncate(source.Name, 18)
			alive := fmt.Sprintf("%d/%d", source.Alive, source.Nodes)
			median := "—"
			if source.MedianLatencyMS > 0 {
				median = fmt.Sprintf("%dms", source.MedianLatencyMS)
			}
			stability := fmt.Sprintf("%.0f%%", source.Stability*100)
			churn := fmt.Sprintf("+%d/-%d", source.Added7d, source.Removed7d)
			score := fmt.Sprintf("%d %s", source.Score, source.Grade)
			if source.Status == "error" || source.Status == "expired" {
				score = p.red(score)
			} else if source.Score >= 75 {
				score = p.green(score)
			} else if source.Score < 60 {
				score = p.amber(score)
			}
			fmt.Fprintf(w, "  %-3d %-5s %-18s %-9s %-9s %-8s %s\n",
				source.Rank, score, name, alive, median, stability, churn)
		}
	}
	fmt.Fprintln(w)

	if len(report.Profiles) > 0 {
		fmt.Fprintln(w, p.bold("输出订阅"))
		for _, profile := range report.Profiles {
			mark := p.green("✓")
			state := fmt.Sprintf("%d 节点 · %d 地区", profile.IncludedCount, profile.RegionCount)
			if !profile.Ready {
				mark = p.amber("!")
				state = "暂无可用节点"
			}
			if !profile.Enabled {
				mark = p.dim("·")
				state = "已停用"
			}
			fmt.Fprintf(w, "  %s %-24s %s\n", mark, truncate(profile.Name, 24), state)
		}
		fmt.Fprintln(w)
	}

	if len(report.Regions) > 0 {
		fmt.Fprintln(w, p.bold("地区分布"))
		limit := len(report.Regions)
		if limit > 8 {
			limit = 8
		}
		for _, region := range report.Regions[:limit] {
			latency := "—"
			if region.AvgLatencyMS > 0 {
				latency = fmt.Sprintf("%dms", region.AvgLatencyMS)
			}
			fmt.Fprintf(w, "  %s %-12s %d/%d   平均 %s\n", region.Flag, region.Name, region.Alive, region.Total, latency)
		}
		if len(report.Regions) > limit {
			fmt.Fprintln(w, p.dim(fmt.Sprintf("  …另有 %d 个地区", len(report.Regions)-limit)))
		}
		fmt.Fprintln(w)
	}

	fmt.Fprintln(w, p.bold("节点墓地"))
	if report.Cemetery.Total == 0 {
		fmt.Fprintln(w, p.dim("  暂无消失节点，机场很稳定。"))
	} else {
		fmt.Fprintf(w, "  累计 %d 个，近 7 天 %d 个\n", report.Cemetery.Total, report.Cemetery.Recent7d)
		for _, record := range report.Cemetery.Records {
			latency := "—"
			if record.LastLatencyMS > 0 {
				latency = fmt.Sprintf("%dms", record.LastLatencyMS)
			}
			fmt.Fprintf(w, "  RIP %-22s %-16s 存活 %d 天  最后 %s  %s\n",
				truncate(record.Name, 22), truncate(record.SourceName, 16), record.AliveDays, latency,
				p.dim(relTime(record.DisappearedAt, report.GeneratedAt)))
		}
	}
	fmt.Fprintln(w)

	fmt.Fprintln(w, p.bold("提醒"))
	if len(report.Warnings) == 0 {
		fmt.Fprintln(w, p.green("  一切正常，没有发现需要处理的问题。"))
	} else {
		for _, warning := range report.Warnings {
			fmt.Fprintln(w, "  "+p.amber("!")+" "+warning)
		}
	}
	fmt.Fprintln(w)
	if report.Score >= 75 {
		fmt.Fprintln(w, p.green("体检完成：网络状态良好。"))
	} else if report.Score >= 60 {
		fmt.Fprintln(w, p.amber("体检完成：存在一些需要关注的问题。"))
	} else {
		fmt.Fprintln(w, p.red("体检完成：建议尽快处理上面的提醒。"))
	}
}

func gradeText(p palette, grade string) string {
	switch grade {
	case "A", "B":
		return p.green(grade + " 级")
	case "C":
		return p.amber(grade + " 级")
	default:
		return p.red(grade + " 级")
	}
}

func truncate(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	if limit <= 1 {
		return string(runes[:limit])
	}
	return string(runes[:limit-1]) + "…"
}

func relTime(at, now time.Time) string {
	if at.IsZero() {
		return "—"
	}
	diff := now.Sub(at)
	if diff < 0 {
		diff = -diff
	}
	switch {
	case diff < time.Minute:
		return "刚刚"
	case diff < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(diff.Minutes()))
	case diff < 24*time.Hour:
		return fmt.Sprintf("%d 小时前", int(diff.Hours()))
	default:
		return fmt.Sprintf("%d 天前", int(diff.Hours()/24))
	}
}
