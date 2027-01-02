package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
)

func (m Model) renderDetailPane(width, height int) string {
	innerW := max(20, width-4)
	var sections []string
	sections = append(sections, m.renderDetailHeader(innerW))
	sections = append(sections, m.renderTabBar())
	sections = append(sections, m.detailVP.View())
	if m.focus == focusReply {
		sections = append(sections, m.renderReplyComposer(innerW))
	}
	st := m.theme.pane
	if m.focus == focusDetail || m.focus == focusReply {
		st = m.theme.paneFocused
	}
	return st.Width(width - 2).Height(height - 2).Render(strings.Join(sections, "\n"))
}

func (m Model) renderDetailHeader(width int) string {
	row, ok := m.selectedRow()
	if !ok {
		if m.allRunsMode {
			return m.theme.title.Render("All Factory Activity") + "\n" + m.theme.muted.Render("Showing runs across all tasks")
		}
		return m.theme.title.Render("No task selected") + "\n" + m.theme.muted.Render("Waiting for tasks…")
	}
	c := row.card
	head := m.theme.title.Render(truncate(fmt.Sprintf("#%s  %s", c.ID, c.Title), width))

	meta := []string{
		fmt.Sprintf("Stage: %s", c.Stage),
	}
	if kind := m.stageKind(c.Stage); kind != "" {
		meta[0] += " (" + kind + ")"
	}
	if age := formatAgeMinutes(c.StageAgeMinutes); age != "" {
		meta = append(meta, "Age: "+age)
	}
	if c.Environment != "" {
		meta = append(meta, "Env: "+c.Environment)
	}
	if c.PR != nil && c.PR.Number > 0 {
		pr := fmt.Sprintf("PR #%d", c.PR.Number)
		if c.PR.CI != "" {
			pr += " (" + c.PR.CI + ")"
		}
		meta = append(meta, pr)
	}
	line2 := m.theme.muted.Render(truncate(strings.Join(meta, "  ·  "), width))
	line3 := m.renderNextSummaryLine(c.Stage, c.Environment, width)
	return strings.Join([]string{head, line2, line3}, "\n")
}

func (m Model) renderNextSummaryLine(stage, env string, width int) string {
	next := m.opts.Backend.NextStates(stage, env)
	if len(next) == 0 {
		return m.theme.muted.Render("Next: (terminal / no transitions)")
	}
	var items []string
	for _, tr := range next {
		if tr.Kind == "wait" {
			items = append(items, "wait("+truncate(tr.Condition, 28)+")")
			continue
		}
		items = append(items, fmt.Sprintf("%s → %s", tr.Trigger, tr.Target))
		if len(items) >= 3 {
			break
		}
	}
	if len(next) > 3 {
		items = append(items, fmt.Sprintf("+%d more", len(next)-3))
	}
	return m.theme.accent.Render("Next: ") + m.theme.muted.Render(truncate(strings.Join(items, "  |  "), max(10, width-6)))
}

type tabItem struct {
	id    detailTab
	label string
}

func (m Model) detailHeaderHeight() int {
	if _, ok := m.selectedRow(); ok {
		return 3
	}
	return 2
}

func (m Model) tabItems() []tabItem {
	row, hasRow := m.selectedRow()
	activeDot := ""
	if hasRow && m.activeTaskSet()[row.key] {
		activeDot = " ●"
	} else if m.allRunsMode && m.activeRunCount() > 0 {
		activeDot = " ●"
	}
	commentsLabel := "3 Comments"
	if m.detail != nil && hasRow && m.detailKey == row.key {
		commentsLabel = fmt.Sprintf("3 Comments (%d)", len(m.detail.Comments))
	}
	if hasRow && row.card.NeedsReply {
		commentsLabel += " ?"
	}
	return []tabItem{
		{tabOverview, "1 Overview"},
		{tabActivity, "2 Activity" + activeDot},
		{tabComments, commentsLabel},
	}
}

func (m Model) renderTabBar() string {
	tabs := m.tabItems()
	parts := make([]string, 0, len(tabs))
	for _, t := range tabs {
		if m.tab == t.id {
			parts = append(parts, m.theme.tabActive.Render(t.label))
		} else {
			parts = append(parts, m.theme.tabInactive.Render(t.label))
		}
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, parts...)
}

func (m Model) renderTabContent(width int) string {
	switch m.tab {
	case tabActivity:
		return m.renderActivityTab(width)
	case tabComments:
		return m.renderCommentsTab(width)
	default:
		return m.renderOverviewTab(width)
	}
}

func (m Model) renderOverviewTab(width int) string {
	row, ok := m.selectedRow()
	if !ok {
		return m.theme.muted.Render("No active task selected.")
	}
	c := row.card
	var b strings.Builder

	b.WriteString(m.theme.title.Render("STATE & NEXT STATES") + "\n")
	if st, found := m.findStageInfo(c.Stage); found {
		line := fmt.Sprintf("  Current: %s (%s)", st.Name, st.Kind)
		if st.Owner != "" {
			line += " · owner node: " + st.Owner
		}
		if st.TimeoutMinutes > 0 {
			line += fmt.Sprintf(" · timeout: %s", formatAgeMinutes(st.TimeoutMinutes))
		}
		b.WriteString(line + "\n")
	}
	next := m.opts.Backend.NextStates(c.Stage, c.Environment)
	if len(next) == 0 {
		b.WriteString("  " + m.theme.muted.Render("No outgoing transitions (terminal stage).") + "\n")
	} else {
		for _, tr := range next {
			b.WriteString("  " + formatNextTransition(tr, width-2) + "\n")
		}
	}

	if len(c.Labels) > 0 || c.Assignee != "" || c.URL != "" {
		b.WriteString("\n" + m.theme.title.Render("METADATA") + "\n")
		if len(c.Labels) > 0 {
			b.WriteString("  Labels:   " + strings.Join(c.Labels, ", ") + "\n")
		}
		if c.Assignee != "" {
			b.WriteString("  Assignee: " + c.Assignee + "\n")
		}
		if c.URL != "" {
			b.WriteString("  URL:      " + c.URL + "\n")
		}
	}

	if m.detailErr != "" {
		b.WriteString("\n" + m.theme.danger.Render("Error loading detail: "+m.detailErr) + "\n")
		return b.String()
	}
	if m.detail == nil || m.detailKey != row.key {
		b.WriteString("\n" + m.theme.muted.Render("Loading task details…") + "\n")
		return b.String()
	}

	if len(m.detail.History) > 0 {
		b.WriteString("\n" + m.theme.title.Render("STAGE HISTORY") + "\n")
		start := max(0, len(m.detail.History)-8)
		for i := len(m.detail.History) - 1; i >= start; i-- {
			h := m.detail.History[i]
			ts := ""
			if !h.At.IsZero() {
				ts = h.At.Local().Format("01-02 15:04") + "  "
			}
			by := ""
			if h.By != "" {
				by = "  " + m.theme.muted.Render("by "+h.By)
			}
			b.WriteString(fmt.Sprintf("  %s→ %s%s\n", m.theme.muted.Render(ts), h.Stage, by))
		}
	}

	if body := strings.TrimSpace(m.detail.Body); body != "" {
		b.WriteString("\n" + m.theme.title.Render("DESCRIPTION") + "\n")
		b.WriteString(wrapText(body, width) + "\n")
	}
	return b.String()
}

func formatNextTransition(tr ui.NextTransition, width int) string {
	switch tr.Kind {
	case "wait":
		return fmt.Sprintf("◌ wait: %s", truncate(tr.Condition, max(10, width-8)))
	case "outcome":
		prefix := fmt.Sprintf("▸ [%s]", tr.Trigger)
		if tr.Node != "" {
			prefix = fmt.Sprintf("▸ %s.%s", tr.Node, tr.Trigger)
		}
		return fmt.Sprintf("%s  ──▶  %s", prefix, tr.Target)
	case "evidence":
		return fmt.Sprintf("▸ evidence  ──▶  %s  (%s)", tr.Target, truncate(tr.Condition, 40))
	case "after":
		return fmt.Sprintf("↳ %s  ──▶  %s", tr.Trigger, tr.Target)
	default:
		line := fmt.Sprintf("▸ on %s  ──▶  %s", tr.Trigger, tr.Target)
		if tr.RuleID != "" {
			line += "  [" + tr.RuleID + "]"
		}
		return truncate(line, max(12, width))
	}
}

func (m Model) renderActivityTab(width int) string {
	runs := m.visibleRuns()
	var b strings.Builder

	scope := "TASK RUNS"
	if m.allRunsMode {
		scope = "ALL FACTORY RUNS"
	}
	followStr := "follow:off"
	if m.followLog {
		followStr = "follow:on"
	}
	b.WriteString(m.theme.title.Render(scope) + "  " + m.theme.muted.Render(fmt.Sprintf("([ / ] cycle · a toggle scope · f %s)", followStr)) + "\n")

	if len(runs) == 0 {
		b.WriteString("\n" + m.theme.muted.Render("No recorded agent runs yet."))
		return b.String()
	}

	var current *ui.RunView
	limit := min(len(runs), 6)
	for i := 0; i < limit; i++ {
		r := runs[i]
		mark := "  "
		if r.RunID == m.selectedRunID {
			mark = "▸ "
			cp := r
			current = &cp
		}
		dur := m.runDuration(r)
		taskPart := ""
		if m.allRunsMode && r.TaskID != "" {
			taskPart = "#" + r.TaskID + " "
		}
		modelPart := r.Model
		if modelPart == "" {
			modelPart = r.Agent
		}
		line := fmt.Sprintf("%s%s %s%s · %s · %s", mark, m.theme.runStateBadge(r.State), taskPart, r.Node, modelPart, dur)
		if r.Outcome != "" {
			line += " · " + r.Outcome
		}
		b.WriteString(truncate(line, width) + "\n")
	}

	if current != nil {
		b.WriteString("\n" + m.theme.title.Render("AGENT OUTPUT") + "  " + m.theme.muted.Render(current.RunID))
		if u := formatUsage(current.Usage); u != "" {
			b.WriteString("  " + m.theme.muted.Render(u))
		}
		b.WriteString("\n")
		if current.Note != "" {
			b.WriteString(m.theme.muted.Render("Note: "+truncate(current.Note, width-6)) + "\n")
		}
		if strings.TrimSpace(m.runLogText) == "" {
			b.WriteString(m.theme.muted.Render("(waiting for output.log…)"))
		} else {
			b.WriteString(m.runLogText)
		}
	}
	return b.String()
}

// waitText says what a person has to do.
func (m Model) waitText(w ui.Wait, width int) string {
	title, hint := "WAITING FOR REPLY", "press r to reply"
	switch w.How {
	case ui.HowReview:
		title, hint = "WAITING FOR REVIEW", "review the pull request"
	case ui.HowWork:
		title, hint = "WAITING FOR A PERSON", "the step has no agent"
	}
	if w.Group != "" {
		hint = "group " + w.Group + " · " + hint
	}
	if w.Node != "" {
		hint = "step " + w.Node + " · " + hint
	}
	text := m.theme.warn.Render(title) + m.theme.muted.Render(" ("+hint+")")
	if w.Question != "" {
		text += "\n" + wrapText(w.Question, width)
	}
	for _, r := range w.Replies {
		text += "\n" + wrapText(strings.TrimSuffix("- "+r.Text+": "+r.Description, ": "), width)
	}
	return text
}

func (m Model) renderCommentsTab(width int) string {
	row, ok := m.selectedRow()
	if !ok {
		return m.theme.muted.Render("No task selected.")
	}
	if m.detailErr != "" {
		return m.theme.danger.Render("Error loading comments: " + m.detailErr)
	}
	if m.detail == nil || m.detailKey != row.key {
		return m.theme.muted.Render("Loading comments…")
	}

	var b strings.Builder
	for _, w := range m.detail.WaitingOn {
		if w.Who == ui.WaitPerson {
			b.WriteString(m.theme.callout.Width(max(20, width-2)).Render(m.waitText(w, max(16, width-6))) + "\n\n")
		}
	}

	if len(m.detail.Comments) == 0 {
		b.WriteString(m.theme.muted.Render("No comments on this task yet. Press r to add a reply."))
		return b.String()
	}
	for _, c := range m.detail.Comments {
		role := "human"
		authorStyle := m.theme.accent
		if c.IsBot {
			role = "bot"
			authorStyle = m.theme.muted
		}
		who := c.Author
		if who == "" {
			who = role
		}
		ts := ""
		if !c.CreatedAt.IsZero() {
			ts = " · " + c.CreatedAt.Local().Format("01-02 15:04")
		}
		b.WriteString(fmt.Sprintf("%s %s\n", authorStyle.Render(who), m.theme.muted.Render("("+role+")"+ts)))
		b.WriteString(wrapText(strings.TrimSpace(c.Body), width) + "\n\n")
	}
	return b.String()
}

func (m Model) renderReplyComposer(width int) string {
	row, _ := m.selectedRow()
	title := m.theme.accent.Render(fmt.Sprintf("Reply to #%s", row.card.ID)) +
		"  " + m.theme.muted.Render("(Ctrl+S send · Esc cancel)")
	return m.theme.replyBox.Width(max(20, width-2)).Render(title + "\n" + m.replyBox.View())
}

func (m Model) findStageInfo(name string) (ui.StageInfo, bool) {
	for _, s := range m.factory.Stages {
		if s.Name == name {
			return s, true
		}
	}
	return ui.StageInfo{}, false
}

func (m Model) runDuration(r ui.RunView) string {
	if r.StartedAt.IsZero() {
		return ""
	}
	end := m.now()
	if r.FinishedAt != nil && !r.FinishedAt.IsZero() {
		end = *r.FinishedAt
	}
	return formatDuration(end.Sub(r.StartedAt))
}

func wrapText(text string, width int) string {
	if width <= 10 {
		return text
	}
	var out []string
	for _, para := range strings.Split(text, "\n") {
		if len(para) <= width {
			out = append(out, para)
			continue
		}
		words := strings.Fields(para)
		if len(words) == 0 {
			out = append(out, "")
			continue
		}
		line := words[0]
		for _, w := range words[1:] {
			if len(line)+1+len(w) > width {
				out = append(out, line)
				line = w
			} else {
				line += " " + w
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
