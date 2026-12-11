package openmeter

import (
	"net/url"
	"slices"
	"strconv"

	"github.com/nebari-dev/llm-serving-pack/usage-console/server/internal/model"
)

// receiptFilter is Traffic's query: any of the values named for a
// dimension, every named dimension, and the receipt time in [since, before)
// (epoch ms; 0 leaves that end open).
type receiptFilter struct {
	key, team, project, model, verdict, surface, agent, instance, user []string
	since, before                                                      int64
}

func filterOf(q url.Values, tags bool) receiptFilter {
	ms := func(name string) int64 {
		v, _ := strconv.ParseInt(q.Get(name), 10, 64)
		return v
	}
	f := receiptFilter{
		key: q["key"], team: q["team"], project: q["project"], model: q["model"], verdict: q["verdict"],
		since: ms("since"), before: ms("before"),
	}
	// Without the meters' tag dimensions these filters don't exist (Server.TagDimensions).
	if tags {
		f.surface, f.agent, f.instance, f.user = q["surface"], q["agent"], q["instance"], q["user"]
	}
	return f
}

// fields is what a filter compares, for a receipt or a meter row.
type fields struct {
	key, team, project, model, verdict, surface, agent, instance, user string
}

func (f receiptFilter) match(v fields) bool {
	in := func(vals []string, v string) bool { return len(vals) == 0 || slices.Contains(vals, v) }
	return in(f.key, v.key) && in(f.team, v.team) && in(f.project, v.project) && in(f.model, v.model) && in(f.verdict, v.verdict) &&
		in(f.surface, v.surface) && in(f.agent, v.agent) && in(f.instance, v.instance) && in(f.user, v.user)
}

func (f receiptFilter) matchReceipt(r model.Receipt) bool {
	return f.match(fields{key: r.KeyID, team: r.Team, project: r.ProjectID, model: r.ResolvedModel, verdict: r.Verdict, surface: r.Surface, agent: r.Agent, instance: r.Instance, user: r.Actor})
}

// inWindow says where ms falls: before the window (older than since), in
// it, or after it (at or past before).
func (f receiptFilter) inWindow(ms int64) (older, in bool) {
	if f.since > 0 && ms < f.since {
		return true, false
	}
	return false, f.before == 0 || ms < f.before
}

// spendFilterOf is /spend's filter: only the tag and person parameters apply
// to a usage cell.
func spendFilterOf(q url.Values, tags bool) receiptFilter {
	f := filterOf(q, tags)
	return receiptFilter{surface: f.surface, agent: f.agent, instance: f.instance, user: f.user}
}

func (f receiptFilter) matchCell(c cell) bool {
	return f.match(fields{surface: c.Surface, agent: c.Agent, instance: c.Instance, user: c.User})
}

func (f receiptFilter) cells(cs []cell) []cell {
	out := make([]cell, 0, len(cs))
	for _, c := range cs {
		if f.matchCell(c) {
			out = append(out, c)
		}
	}
	return out
}
