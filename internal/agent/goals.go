package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type Goal struct {
	Objective string `json:"objective"`
	Status    string `json:"status"`
}

func (t *Thread) SetGoal(objective string) error {
	objective = strings.TrimSpace(objective)
	if objective == "" {
		return errors.New("goal requires an objective")
	}
	if t.Goal.Status == "active" {
		return errors.New("finish the active goal or use /goal clear first")
	}
	t.Goal = Goal{Objective: objective, Status: "active"}
	return nil
}

func (t *Thread) goalInstructions() string {
	if t.Goal.Status != "active" {
		return ""
	}
	return "\nActive objective: " + t.Goal.Objective +
		"\nEnd with a separate line [GOAL_CONTINUE] only when another autonomous turn can advance this objective. End with [GOAL_COMPLETE] only when verified complete. If blocked or waiting for input, use neither marker."
}

// Only explicit final markers count. Never interpret tool output, quoted
// phrases or intermediate reasoning as an instruction to run another turn.
func goalSignal(answer string) (string, string) {
	trimmed := strings.TrimSpace(answer)
	idx := strings.LastIndexByte(trimmed, '\n') + 1
	switch strings.TrimSpace(trimmed[idx:]) {
	case "[GOAL_CONTINUE]":
		return "continue", strings.TrimSpace(trimmed[:idx])
	case "[GOAL_COMPLETE]":
		return "completed", strings.TrimSpace(trimmed[:idx])
	}
	var marker struct {
		Status string `json:"goal_status"`
		More   bool   `json:"needs_continuation"`
	}
	if json.Unmarshal([]byte(trimmed), &marker) == nil {
		if marker.Status == "completed" || marker.Status == "complete" {
			return "completed", answer
		}
		if marker.More || marker.Status == "continue" {
			return "continue", answer
		}
	}
	return "", answer
}

// Run bounds autonomous turns independently from tool calls within one turn.
func (a *Agent) Run(ctx context.Context, prompt string, autonomous bool) (string, error) {
	maxTurns := a.Config.MaxGoalTurns
	if maxTurns == 0 {
		maxTurns = 8
	}
	if !autonomous {
		maxTurns = 1
	}
	remaining := maxContinuations
	for n := 1; ; n++ {
		answer, err := a.turnWithRecovery(ctx, prompt, &remaining)
		if err != nil || !a.continueGoal || !autonomous {
			return answer, err
		}
		if n >= maxTurns {
			msg := fmt.Sprintf("goal still active after %d turns", maxTurns)
			return answer, a.warn(Object{"code": "goal_turn_limit", "message": msg, "max_turns": maxTurns})
		}
		prompt = "Continue the active objective using the previous results. Check progress and report any blockers."
	}
}
func (a *Agent) warn(data Object) error {
	if a.Warning != nil && a.Events == nil {
		fmt.Fprintln(a.Warning, data["message"])
	}
	return a.emit("warning", data)
}
