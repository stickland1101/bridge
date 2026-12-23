package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

type taskDBFlags struct {
	db            string
	lane          string
	title         string
	owner         string
	token         string
	epoch         int64
	ttl           time.Duration
	sla           time.Duration
	to            string
	reason        string
	state         string
	out           string
	openOnly      bool
	jsonOut       bool
	limit         int
	limitExplicit bool
	category      string
	priority      int64
	readyAt       int64
	dependsOn     string
	blocked       bool
	metadata      string
	mode          string
	key           string
	since         int64
}

func openTasksDB(ctx context.Context, f taskDBFlags) (*bridgedb.Store, error) {
	path := strings.TrimSpace(f.db)
	if path == "" {
		path = bridgedb.DefaultPath()
	}
	return bridgedb.Open(ctx, bridgedb.Options{Path: path, Role: "bridge-tasks", NoRegister: true})
}

func taskOwner(f taskDBFlags) string {
	if v := strings.TrimSpace(f.owner); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("BRIDGE_TASK_OWNER")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("USER")); v != "" {
		return v
	}
	return "cli"
}

func taskToken(f taskDBFlags) string {
	if v := strings.TrimSpace(f.token); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv("BRIDGE_TASK_TOKEN"))
}

func taskEpoch(f taskDBFlags) int64 {
	if f.epoch != 0 {
		return f.epoch
	}
	if raw := strings.TrimSpace(os.Getenv("BRIDGE_TASK_EPOCH")); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return v
		}
	}
	return 0
}

func taskExit(err error) {
	fmt.Fprintf(os.Stderr, "bridge tasks: %v\n", err)
	os.Exit(1)
}

func writeTaskMachine(w *os.File, t bridgedb.Task) {
	fmt.Fprintf(w, "task_id=%s state=%s epoch=%d lane_id=%s claim_owner=%s executor_role=%s\n",
		t.TaskID, t.State, t.Epoch, t.LaneID, t.ClaimOwner, t.ExecutorRole)
}

func runTasksDBSub(sub string, rest []string, f taskDBFlags) {
	ctx := context.Background()
	switch sub {
	case "list":
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		tasks, err := st.ListTasks(ctx, bridgedb.TaskFilter{
			State: strings.TrimSpace(f.state), LaneID: strings.TrimSpace(f.lane),
			Owner: strings.TrimSpace(f.owner), Limit: f.limit,
		})
		if err != nil {
			taskExit(err)
		}
		if f.jsonOut {
			writeJSON(os.Stdout, tasks)
			return
		}
		if len(tasks) == 0 {
			fmt.Fprintln(os.Stdout, "暂无 DB task 记录")
			return
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "TASK_ID\tSTATE\tLANE\tOWNER\tEPOCH\tEXECUTOR\tSLA_DEADLINE\tUPDATED\tTITLE")
		for _, t := range tasks {
			sla := "-"
			if t.SLADeadlineAt > 0 {
				sla = time.UnixMilli(t.SLADeadlineAt).UTC().Format(time.RFC3339)
			}
			exec := t.ExecutorRole
			if t.ExecutorDemotedTo != "" {
				exec += "->" + t.ExecutorDemotedTo
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n",
				t.TaskID, t.State, t.LaneID, t.ClaimOwner, t.Epoch, exec, sla,
				fmtTaskTime(t.UpdatedAt), t.Title)
		}
		_ = tw.Flush()
	case "show", "events":
		if len(rest) == 0 {
			taskExit(fmt.Errorf("用法: bridge tasks db %s <task_id> [-db PATH] [-json]", sub))
		}
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		task, err := st.GetTask(ctx, rest[0])
		if err != nil {
			taskExit(err)
		}
		events, err := st.ListTaskEvents(ctx, rest[0], 0)
		if err != nil {
			taskExit(err)
		}
		if f.jsonOut {
			if sub == "events" {
				writeJSON(os.Stdout, events)
				return
			}
			writeJSON(os.Stdout, map[string]any{"task": task, "events": events})
			return
		}
		if sub == "events" {
			writeTaskEvents(os.Stdout, events)
			return
		}
		rows := [][2]string{
			{"task_id", task.TaskID}, {"trace_id", task.TraceID}, {"state", task.State},
			{"lane_id", task.LaneID}, {"source", task.Source}, {"title", task.Title},
			{"repo", task.Repo}, {"branch", task.Branch}, {"marker", task.Marker},
			{"claim_owner", task.ClaimOwner}, {"claim_expires_at", fmtTaskTime(task.ClaimExpiresAt)},
			{"epoch", fmt.Sprint(task.Epoch)}, {"sla_deadline_at", fmtTaskTime(task.SLADeadlineAt)},
			{"executor_role", task.ExecutorRole}, {"executor_demoted_to", task.ExecutorDemotedTo},
			{"created_at", fmtTaskTime(task.CreatedAt)}, {"updated_at", fmtTaskTime(task.UpdatedAt)},
		}
		for _, row := range rows {
			if strings.TrimSpace(row[1]) == "" || row[1] == "-" {
				continue
			}
			fmt.Fprintf(os.Stdout, "%-20s %s\n", row[0], row[1])
		}
		fmt.Fprintln(os.Stdout, "events:")
		writeTaskEvents(os.Stdout, events)
	case "snapshot":
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		snap, err := st.TaskSnapshot(ctx, f.limit)
		if err != nil {
			taskExit(err)
		}
		if f.jsonOut {
			writeJSON(os.Stdout, snap)
			return
		}
		fmt.Fprintf(os.Stdout, "tasks=%d events=%d active_claims=%d states=%v\n", snap.TotalTasks, snap.TotalEvents, snap.ActiveClaims, snap.StateCounts)
	case "create", "enqueue":
		if len(rest) == 0 {
			taskExit(fmt.Errorf("用法: bridge tasks db %s <task_id> [-title T] [-lane L] [-sla DUR] [-db PATH] [-json]", sub))
		}
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		title := strings.TrimSpace(f.title)
		if title == "" {
			title = rest[0]
		}
		var slaDeadline int64
		if f.sla > 0 {
			slaDeadline = time.Now().Add(f.sla).UnixMilli()
		}
		meta, err := taskAdmissionMetadataJSON(f)
		if err != nil {
			taskExit(err)
		}
		task, err := st.CreateTask(ctx, bridgedb.TaskCreate{
			TaskID: rest[0], Title: title, LaneID: strings.TrimSpace(f.lane),
			Source: "bridge", SLADeadlineAt: slaDeadline,
			State: strings.TrimSpace(f.state), MetadataJSON: meta,
		})
		if err != nil {
			taskExit(err)
		}
		if f.jsonOut {
			writeJSON(os.Stdout, task)
			return
		}
		writeTaskMachine(os.Stdout, task)
	case "claim":
		if len(rest) == 0 {
			taskExit(fmt.Errorf("用法: bridge tasks db claim <task_id> [-owner NAME] [-ttl 45m] [-db PATH] [-json]"))
		}
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		claim, err := st.ClaimTask(ctx, rest[0], taskOwner(f), f.ttl)
		if err != nil {
			taskExit(err)
		}
		if f.jsonOut {
			writeJSON(os.Stdout, claim)
			return
		}
		fmt.Fprintf(os.Stdout, "task_id=%s owner=%s epoch=%d expires_at=%d token=%s\n",
			claim.TaskID, claim.Owner, claim.Epoch, claim.ExpiresAt, claim.Token)
	case "start":
		if len(rest) == 0 {
			taskExit(fmt.Errorf("用法: bridge tasks db start <task_id> [-owner NAME] [-token TOKEN] [-epoch N] [-db PATH] [-json]"))
		}
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		task, err := st.StartTask(ctx, rest[0], taskOwner(f), taskToken(f), taskEpoch(f))
		if err != nil {
			taskExit(err)
		}
		if f.jsonOut {
			writeJSON(os.Stdout, task)
			return
		}
		writeTaskMachine(os.Stdout, task)
	case "transition", "settle", "merge", "deploy", "deployed", "canary", "done":
		to := strings.TrimSpace(f.to)
		if sub != "transition" {
			to = sub
			if sub == "settle" {
				to = bridgedb.TaskStateSettled
			}
			if sub == "merge" {
				to = bridgedb.TaskStateMerged
			}
			if sub == "deploy" || sub == "deployed" {
				to = bridgedb.TaskStateDeployed
			}
		}
		if len(rest) == 0 {
			taskExit(fmt.Errorf("用法: bridge tasks db %s <task_id> [to_state] [-to STATE] [-owner NAME] [-token TOKEN] [-epoch N] [-reason TEXT] [-db PATH] [-json]", sub))
		}
		if to == "" && len(rest) > 1 {
			to = rest[1]
		}
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		task, err := st.TransitionTask(ctx, rest[0], to, taskOwner(f), taskToken(f), taskEpoch(f), f.reason)
		if err != nil {
			taskExit(err)
		}
		if f.jsonOut {
			writeJSON(os.Stdout, task)
			return
		}
		writeTaskMachine(os.Stdout, task)
	case "renew":
		if len(rest) == 0 {
			taskExit(fmt.Errorf("用法: bridge tasks db renew <task_id> [-owner NAME] [-token TOKEN] [-epoch N] [-ttl 45m] [-db PATH] [-json]"))
		}
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		claim, err := st.RenewTaskClaim(ctx, rest[0], taskOwner(f), taskToken(f), taskEpoch(f), f.ttl)
		if err != nil {
			taskExit(err)
		}
		if f.jsonOut {
			writeJSON(os.Stdout, claim)
			return
		}
		fmt.Fprintf(os.Stdout, "task_id=%s owner=%s epoch=%d expires_at=%d\n", claim.TaskID, claim.Owner, claim.Epoch, claim.ExpiresAt)
	case "reap":
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		reaped, err := st.ReapExpiredTaskClaims(ctx)
		if err != nil {
			taskExit(err)
		}
		if f.jsonOut {
			writeJSON(os.Stdout, reaped)
			return
		}
		fmt.Fprintf(os.Stdout, "reaped=%d\n", len(reaped))
		for _, r := range reaped {
			fmt.Fprintf(os.Stdout, "task_id=%s owner=%s state=%s old_epoch=%d new_epoch=%d\n", r.TaskID, r.Owner, r.PreviousState, r.Epoch, r.NewEpoch)
		}
	case "demote":
		if len(rest) == 0 {
			taskExit(fmt.Errorf("用法: bridge tasks db demote <task_id> <background|attachment> [-reason TEXT] [-db PATH] [-json]"))
		}
		role := strings.TrimSpace(f.to)
		if role == "" && len(rest) > 1 {
			role = rest[1]
		}
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		task, err := st.DemoteExecutorTask(ctx, rest[0], role, f.reason)
		if err != nil {
			taskExit(err)
		}
		if f.jsonOut {
			writeJSON(os.Stdout, task)
			return
		}
		writeTaskMachine(os.Stdout, task)
		fmt.Fprintf(os.Stdout, "executor_role=%s executor_demoted_to=%s\n", task.ExecutorRole, task.ExecutorDemotedTo)
	case "reconcile":
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		rec, err := st.ReconcileTasks(ctx)
		if err != nil {
			taskExit(err)
		}
		if f.jsonOut {
			writeJSON(os.Stdout, rec)
		} else {
			fmt.Fprintf(os.Stdout, "ok=%t tasks=%d events=%d active_claims=%d expired=%d sla_overdue=%d running_without_claim=%d missing_events=%d state_mismatches=%d orphan_events=%d missing_lane_tasks=%d lane_mismatches=%d invalid_states=%d errors=%d\n",
				rec.OK, rec.Tasks, rec.Events, rec.ActiveClaims, len(rec.ExpiredClaims), len(rec.SLAOverdue),
				len(rec.RunningWithoutClaim), len(rec.MissingTaskEvents), len(rec.StateMismatches),
				len(rec.OrphanEvents), len(rec.MissingLaneTasks), len(rec.LaneStateMismatches), len(rec.InvalidStates), len(rec.Errors))
		}
		if !rec.OK {
			os.Exit(1)
		}
	case "admit", "admission":
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		key := strings.TrimSpace(f.key)
		if key == "" {
			if strings.TrimSpace(f.mode) == bridgedb.TaskAdmissionModeClaim {
				taskExit(fmt.Errorf("claim 模式必须提供 -key（幂等/防双派）"))
			}
			key = fmt.Sprintf("shadow-%d", time.Now().UnixNano())
		}
		limit := f.limit
		if !f.limitExplicit {
			limit = 0
		}
		round, err := st.AdmitTasks(ctx, bridgedb.TaskAdmissionOptions{
			Mode: f.mode, RoundKey: key, Owner: taskOwner(f), Limit: limit, TTL: f.ttl,
		})
		if err != nil {
			taskExit(err)
		}
		if f.jsonOut {
			writeJSON(os.Stdout, round)
			return
		}
		fmt.Fprintf(os.Stdout, "round_id=%d key=%s mode=%s outcome=%s limit=%d selected=%d infra=%d claimed=%d replayed=%t hash=%s\n",
			round.RoundID, round.RoundKey, round.Mode, round.Outcome, round.Limit, round.SelectedN, round.InfraN, round.ClaimedN, round.Replayed, round.RoundHash)
		for _, d := range round.Decision.Selected {
			extra := ""
			if d.Token != "" {
				extra = " token=" + d.Token
			}
			if d.Reason != "" {
				extra += " reason=" + d.Reason
			}
			fmt.Fprintf(os.Stdout, "  rank=%d task_id=%s category=%s score=%d fence_epoch=%d claimed=%t owner=%s expires_at=%d%s\n",
				d.Rank, d.TaskID, d.Category, d.Score, d.FenceEpoch, d.Claimed, d.ClaimOwner, d.ClaimExpiresAt, extra)
		}
	case "admit-log", "admission-log":
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		rounds, err := st.ListTaskAdmissionRounds(ctx, f.limit)
		if err != nil {
			taskExit(err)
		}
		if f.jsonOut {
			writeJSON(os.Stdout, rounds)
			return
		}
		for _, r := range rounds {
			fmt.Fprintf(os.Stdout, "round=%d key=%s mode=%s outcome=%s selected=%d infra=%d claimed=%d at=%s\n",
				r.RoundID, r.RoundKey, r.Mode, r.Outcome, r.SelectedN, r.InfraN, r.ClaimedN, fmtTaskTime(r.CreatedAt))
		}
	case "admit-replay", "admission-replay":
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		rep, err := st.ReplayTaskAdmission(ctx)
		if err != nil {
			taskExit(err)
		}
		if f.jsonOut {
			writeJSON(os.Stdout, rep)
		} else {
			fmt.Fprintf(os.Stdout, "ok=%t rounds=%d claimed=%d errors=%v\n", rep.OK, rep.Rounds, rep.Claimed, rep.Errors)
		}
		if !rep.OK {
			os.Exit(1)
		}
	case "admit-diff", "admission-diff":
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		diff, err := st.DiffTaskAdmission(ctx, f.since)
		if err != nil {
			taskExit(err)
		}
		if f.jsonOut {
			writeJSON(os.Stdout, diff)
			return
		}
		fmt.Fprintf(os.Stdout, "agreement=%d admission_only=%v manual_only=%v epoch_mismatch=%v\n",
			diff.Agreement, diff.AdmissionOnly, diff.ManualOnly, diff.EpochMismatch)
	case "plan", "export":
		st, err := openTasksDB(ctx, f)
		if err != nil {
			taskExit(err)
		}
		defer st.Close()
		opts := bridgedb.TaskPlanOptions{State: strings.TrimSpace(f.state), OpenOnly: f.openOnly}
		if f.jsonOut {
			items, err := st.TaskPlanItems(ctx, opts)
			if err != nil {
				taskExit(err)
			}
			writeJSON(os.Stdout, items)
			return
		}
		plan, err := st.ExportTaskPlan(ctx, opts)
		if err != nil {
			taskExit(err)
		}
		if out := strings.TrimSpace(f.out); out != "" && out != "-" {
			if err := os.WriteFile(out, []byte(plan), 0o644); err != nil {
				taskExit(err)
			}
			fmt.Fprintf(os.Stdout, "plan written: %s (%d bytes)\n", out, len(plan))
			return
		}
		fmt.Fprint(os.Stdout, plan)
	default:
		taskExit(fmt.Errorf("未知 tasks db 子命令 %q（支持 list|show|events|snapshot|create|enqueue|claim|start|transition|settle|merge|deploy|canary|done|renew|reap|demote|reconcile|plan|export|admit|admit-log|admit-replay|admit-diff）", sub))
	}
}

func taskAdmissionMetadataJSON(f taskDBFlags) (string, error) {
	m := map[string]any{}
	if raw := strings.TrimSpace(f.metadata); raw != "" {
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return "", fmt.Errorf("metadata 不是 JSON object: %w", err)
		}
	}
	if v := strings.TrimSpace(f.category); v != "" {
		m["category"] = v
	}
	if f.priority != 0 {
		m["priority"] = f.priority
	}
	if f.readyAt != 0 {
		m["ready_at"] = f.readyAt
	}
	if v := strings.TrimSpace(f.dependsOn); v != "" {
		deps := []string{}
		for _, d := range strings.Split(v, ",") {
			if d = strings.TrimSpace(d); d != "" {
				deps = append(deps, d)
			}
		}
		m["depends_on"] = deps
	}
	if f.blocked {
		m["blocked"] = true
	}
	if len(m) == 0 {
		return "", nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func writeTaskEvents(w *os.File, events []bridgedb.TaskEvent) {
	if len(events) == 0 {
		fmt.Fprintln(w, "（无事件）")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "EVENT\tKIND\tFROM\tTO\tSOURCE\tREASON\tAT")
	for _, e := range events {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n",
			e.EventID, e.Kind, e.FromState, e.ToState, e.Source, e.Reason, fmtTaskTime(e.CreatedAt))
	}
	_ = tw.Flush()
}
