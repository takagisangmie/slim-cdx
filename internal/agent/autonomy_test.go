package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"slim/internal/provider"
	"slim/internal/tools"
)

func readEvents(t *testing.T, b *bytes.Buffer) []Object {
	t.Helper()
	var events []Object
	for _, line := range bytes.Split(bytes.TrimSpace(b.Bytes()), []byte("\n")) {
		var m Object
		if err := json.Unmarshal(line, &m); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		events = append(events, m)
	}
	return events
}
func TestGoalBoundAndSignals(t *testing.T) {
	var n atomic.Int32
	a := tester(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		fmt.Fprint(w, `{"output_text":"progress\n[GOAL_CONTINUE]"}`)
	})
	var stream bytes.Buffer
	a.Events = &stream
	a.Config.MaxGoalTurns = 2
	if e := a.Thread.SetGoal("first"); e != nil {
		t.Fatal(e)
	}
	if e := a.Thread.SetGoal("second"); e == nil || a.Thread.Goal.Objective != "first" {
		t.Fatal("overwrote active goal")
	}
	if got, e := a.Run(t.Context(), "go", true); e != nil || got != "progress" || n.Load() != 2 {
		t.Fatal(got, e, n.Load())
	}
	events := readEvents(t, &stream)
	last := events[len(events)-1]
	if last["type"] != "warning" || last["code"] != "goal_turn_limit" {
		t.Fatal(last)
	}
	if _, e := a.Run(t.Context(), "pause", false); e != nil || n.Load() != 3 {
		t.Fatal(n.Load(), e)
	}
	a.Thread.Goal = Goal{}
	if _, e := a.Run(t.Context(), "no goal", true); e != nil || n.Load() != 4 {
		t.Fatal(n.Load(), e)
	}
	for text, want := range map[string]string{"quoted [GOAL_CONTINUE]": "", "[GOAL_COMPLETE]": "completed", `{"needs_continuation":true}`: "continue", `{"goal_status":"completed"}`: "completed", "ordinary answer": ""} {
		if got, _ := goalSignal(text); got != want {
			t.Error(text, got)
		}
	}
}

func TestSpendingWarningsAndStop(t *testing.T) {
	var n atomic.Int32
	a := tester(t, func(w http.ResponseWriter, r *http.Request) {
		i := int(n.Add(1))
		costs := []int{0, 70, 10, 5, 15}
		if i >= len(costs) {
			t.Error("request beyond limit")
			return
		}
		fmt.Fprintf(w, `{"output_text":"ok","usage":{"input_tokens":%d}}`, costs[i])
	})
	var stream bytes.Buffer
	a.Events = &stream
	a.Config = Config{MonthlyLimit: 1, InputPrice: 10000}
	for i := 0; i < 4; i++ {
		if _, err := a.Turn(t.Context(), "test"); err != nil {
			t.Fatal(err)
		}
		// A freshly loaded CLI must share the monthly ledger and its flags.
		a.costs = nil
	}
	if _, err := a.Turn(t.Context(), "deny"); err == nil || !strings.Contains(err.Error(), "monthly spending limit") {
		t.Fatal(err)
	}
	var thresholds []any
	for _, event := range readEvents(t, &stream) {
		if event["type"] == "warning" {
			thresholds = append(thresholds, event["threshold_percent"])
			if event["scope"] != "monthly" {
				t.Fatal(event)
			}
		}
	}
	if tools.JSON(thresholds) != "[70,85]" {
		t.Fatal(thresholds)
	}
	status, err := a.Spending()
	if err != nil || status["monthly"].(Object)["percent"] != 100.0 || status["session"].(Object)["spent_usd"] != 1.0 {
		t.Fatal(err, status)
	}
	a.Thread = a.Thread.Fork()
	a.costs = nil
	status, err = a.Spending()
	if err != nil || status["monthly"].(Object)["spent_usd"] != 1.0 || status["session"].(Object)["spent_usd"] != 0.0 {
		t.Fatal(err, status)
	}
}
func TestSessionLimitAndMonthRollover(t *testing.T) {
	c := Config{SessionLimit: 1, OutputPrice: 5000}
	cost := c.estimate(provider.Request{}, provider.Result{Usage: provider.Usage{Output: 200}})
	if cost != 1 || c.estimate(provider.Request{}, provider.Result{}) <= 0 {
		t.Fatal(cost)
	}
	b := budget{id: "one", root: t.TempDir(), ephemeral: true}
	_, warnings, e := b.update(c, cost, false)
	if e != nil || len(warnings) != 2 || warnings[0]["scope"] != "session" {
		t.Fatal(warnings, e)
	}
	if _, _, e = b.update(c, 0, true); e == nil {
		t.Fatal("session limit ignored")
	}
	if _, e = os.Stat(filepath.Join(b.root, ".codex-clone")); !os.IsNotExist(e) {
		t.Fatal("ephemeral thread persisted")
	}
	l := ledger{Month: "2026-12", Monthly: account{USD: 1, Warned: 85}, Sessions: map[string]account{"a": {USD: 2}}}
	l.roll(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if l.Month != "2027-01" || l.Monthly != (account{}) || l.Sessions["a"].USD != 2 {
		t.Fatal(l)
	}
}
func TestConcurrentLedger(t *testing.T) {
	root := t.TempDir()
	var wg sync.WaitGroup
	var count atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b := budget{root: root, id: fmt.Sprint(i)}
			_, warnings, e := b.update(Config{MonthlyLimit: 1}, .125, false)
			if e != nil {
				t.Error(e)
			}
			count.Add(int32(len(warnings)))
		}()
	}
	wg.Wait()
	b := budget{root: root, id: "new"}
	status, _, e := b.update(Config{MonthlyLimit: 1}, 0, false)
	if e != nil || count.Load() != 2 || status["monthly"].(Object)["spent_usd"] != 1.0 {
		t.Fatal(status, e, count.Load())
	}
}

func TestSpendingEnvironment(t *testing.T) {
	c := Config{MonthlyLimit: 5}
	t.Setenv("CODEX_SPENDING_LIMIT_USD", "2.5")
	if e := c.ApplyEnvironment(); e != nil || c.MonthlyLimit != 2.5 {
		t.Fatal(c, e)
	}
	for _, bad := range []string{"NaN", "-1", "+Inf", "abc"} {
		t.Setenv("CODEX_SPENDING_LIMIT_USD", bad)
		if e := c.ApplyEnvironment(); e == nil {
			t.Fatal(bad)
		}
	}
}

func TestEventStreamAndContextOrder(t *testing.T) {
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "{}") }))
	defer hook.Close()
	a := tester(t, func(w http.ResponseWriter, r *http.Request) {
		var in Object
		if e := json.NewDecoder(r.Body).Decode(&in); e != nil {
			t.Error(e)
		}
		system := tools.Str(in, "instructions")
		if strings.Contains(system, "Handle the assigned task.") {
			fmt.Fprint(w, `{"output_text":"worker answer","usage":{"output_tokens":3}}`)
			return
		}
		for _, dynamic := range []string{"dynamic-context", "active-objective", "handoff-note", "Skills available"} {
			if p := strings.Index(system, dynamic); p < 0 || p >= strings.Index(system, "project-instruction") {
				t.Errorf("context order %s in %s", dynamic, system)
			}
		}
		if strings.Contains(tools.JSON(in["input"]), "function_call_output") {
			fmt.Fprint(w, `{"output_text":"complete\n[GOAL_COMPLETE]","usage":{"output_tokens":2}}`)
			return
		}
		fmt.Fprint(w, `{"output":[{"type":"function_call","call_id":"spawn","name":"spawn_agent","arguments":"{\"message\":\"test\"}"},{"type":"function_call","call_id":"wait","name":"wait_agent","arguments":"{}"}],"usage":{"output_tokens":1}}`)
	})
	put(t, filepath.Join(a.Tools.Root, "AGENTS.md"), "project-instruction")
	a.Extra = "dynamic-context"
	a.Thread.Checkpoint = "handoff-note"
	if e := a.Thread.SetGoal("active-objective"); e != nil {
		t.Fatal(e)
	}
	a.Config.Hooks = map[string][]Hook{"PreToolUse": {{URL: hook.URL}}}
	var stream bytes.Buffer
	a.Events = &stream
	answer, e := a.Run(t.Context(), "go", true)
	if e != nil || answer != "complete" || a.Thread.Goal.Status != "completed" {
		t.Fatal(answer, e)
	}
	if e = a.Thread.SetGoal("next"); e != nil {
		t.Fatal(e)
	}
	counts := map[string]int{}
	for _, v := range readEvents(t, &stream) {
		counts[tools.Str(v, "type")]++
	}
	for kind, want := range map[string]int{"subagent.started": 1, "subagent.completed": 1, "hook.triggered": 2, "tool.call": 2, "tool.result": 2} {
		if counts[kind] != want {
			t.Error(kind, counts)
		}
	}
	status, e := a.Spending()
	if e != nil || status["session"].(Object)["spent_usd"] != .000018 {
		t.Fatal(status, e)
	}
}
