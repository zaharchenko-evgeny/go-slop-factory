package tui

import (
	"context"
	"io"

	tea "github.com/charmbracelet/bubbletea"
)

// Run executes the interactive Bubble Tea dashboard until the user quits or ctx ends.
// When opts.StopDaemon is non-nil, quitting gracefully stops the daemon before exiting.
func Run(ctx context.Context, stdin io.Reader, stdout io.Writer, opts Options) (Model, error) {
	progOpts := []tea.ProgramOption{
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
	}
	if stdin != nil {
		progOpts = append(progOpts, tea.WithInput(stdin))
	}
	if stdout != nil {
		progOpts = append(progOpts, tea.WithOutput(stdout))
	}
	if ctx != nil && opts.StopDaemon == nil {
		progOpts = append(progOpts, tea.WithContext(ctx))
	}
	p := tea.NewProgram(NewModel(opts), progOpts...)
	if ctx != nil && opts.StopDaemon != nil {
		go func() {
			<-ctx.Done()
			p.Send(tea.KeyMsg{Type: tea.KeyCtrlC})
		}()
	}
	finalModel, err := p.Run()
	if m, ok := finalModel.(Model); ok {
		return m, err
	}
	return Model{}, err
}
