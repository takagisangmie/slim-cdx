package agent

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slim/internal/provider"
	"slim/internal/security"
	"slim/internal/tools"
	"sync"
	"time"
)

type account struct {
	USD    float64 `json:"spent_usd"`
	Warned int     `json:"warned_percent,omitempty"`
}

type ledger struct {
	Month    string             `json:"month"`
	Monthly  account            `json:"monthly"`
	Sessions map[string]account `json:"sessions"`
}

type budget struct {
	sync.Mutex
	root, id  string
	ephemeral bool
	memory    ledger
	local     account
}

func (a *Agent) budget() *budget {
	if a.costs == nil {
		a.costs = &budget{root: a.Tools.Root, id: a.Thread.ID, ephemeral: a.Ephemeral}
	}
	return a.costs
}

func (c Config) estimate(req provider.Request, r provider.Result) float64 {
	input, output := c.InputPrice, c.OutputPrice
	if input == 0 {
		input = 1
	}
	if output == 0 {
		output = 3
	}
	u := r.Usage
	if u.Input <= 0 && u.Output <= 0 {
		u.Input = (len(req.System) + len(tools.JSON(req.Messages)) + len(tools.JSON(req.Tools)) + 3) / 4
		for _, m := range req.Messages {
			for _, block := range m.Content {
				if block.Image != nil {
					u.Input += 1024
				}
			}
		}
		u.Output = (len(tools.JSON(r.Message)) + 3) / 4
	}
	return (float64(max(0, u.Input))*input + float64(max(0, u.Output))*output) / 1e6
}

func (v account) status(limit float64) Object {
	percent := 0.0
	if limit > 0 {
		percent = math.Round(v.USD/limit*10000) / 100
	}
	return Object{"spent_usd": v.USD, "limit_usd": limit, "percent": percent}
}

func (l *ledger) roll(now time.Time) {
	month := now.UTC().Format("2006-01")
	if month != l.Month {
		l.Month = month
		l.Monthly = account{}
	}
	if l.Sessions == nil {
		l.Sessions = make(map[string]account)
	}
}

// The whole team shares a billing session even across isolated worktrees.
// Read the workspace ledger afresh under a process lock for each transaction.
func (b *budget) update(c Config, charge float64, check bool) (Object, []Object, error) {
	b.Lock()
	defer b.Unlock()
	l := b.memory
	path := ""
	if !b.ephemeral || c.MonthlyLimit > 0 {
		p, e := security.Safe(b.root, ".codex-clone/spending.json", true)
		if e != nil {
			return nil, nil, e
		}
		path = p
		if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			return nil, nil, e
		}
		lockPath, e := security.Safe(b.root, ".codex-clone/spending.lock", true)
		if e != nil {
			return nil, nil, e
		}
		lock, e := lockSpending(lockPath)
		if e != nil {
			return nil, nil, e
		}
		defer lock.Close()
		raw, e := os.ReadFile(path)
		if e == nil {
			if e = json.Unmarshal(raw, &l); e != nil {
				return nil, nil, fmt.Errorf("invalid spending ledger: %w", e)
			}
		} else if !os.IsNotExist(e) {
			return nil, nil, e
		}
	}
	l.roll(time.Now())
	session := l.Sessions[b.id]
	if b.ephemeral {
		session = b.local
	}
	var warnings []Object
	status := Object{"month": l.Month}
	for _, entry := range []struct {
		scope string
		value *account
		limit float64
	}{
		{"monthly", &l.Monthly, c.MonthlyLimit}, {"session", &session, c.SessionLimit},
	} {
		v, limit := entry.value, entry.limit
		if check && limit > 0 && v.USD >= limit {
			return nil, nil, fmt.Errorf("%s spending limit reached ($%.6f of $%.6f)", entry.scope, v.USD, limit)
		}
		v.USD = math.Round((v.USD+charge)*1e9) / 1e9
		status[entry.scope] = v.status(limit)
		if limit <= 0 || charge <= 0 {
			continue
		}
		for _, threshold := range []int{70, 85} {
			if v.Warned >= threshold || math.Round(v.USD/limit*1e9) < float64(threshold)*1e7 {
				continue
			}
			v.Warned = threshold
			w := v.status(limit)
			w["code"] = "spending_threshold"
			w["scope"] = entry.scope
			w["threshold_percent"] = threshold
			w["message"] = fmt.Sprintf("Estimated %s spending reached %d%% of the limit", entry.scope, threshold)
			warnings = append(warnings, w)
		}
	}
	if charge > 0 {
		if b.ephemeral {
			b.local = session
		} else {
			l.Sessions[b.id] = session
		}
		if path != "" {
			data, err := json.Marshal(l)
			if err != nil {
				return nil, nil, err
			}
			if err = tools.Atomic(path, data); err != nil {
				return nil, nil, err
			}
		} else {
			b.memory = l
		}
	}
	return status, warnings, nil
}

func (a *Agent) Spending() (Object, error) {
	status, _, err := a.budget().update(a.Config, 0, false)
	return status, err
}

func (a *Agent) checkLimit() error {
	if a.Config.MonthlyLimit == 0 && a.Config.SessionLimit == 0 {
		return nil
	}
	_, _, e := a.budget().update(a.Config, 0, true)
	return e
}

func (a *Agent) recordCost(req provider.Request, res provider.Result) error {
	_, warnings, err := a.budget().update(a.Config, a.Config.estimate(req, res), false)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		if e := a.warn(w); e != nil {
			return e
		}
	}
	return nil
}
