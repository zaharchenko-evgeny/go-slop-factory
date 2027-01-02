package runtimekit

// The FACTORY_* variables that bind an agent run: the surface sets them on the agent process and
// `factory` commands inside the run read them.
const (
	EnvDir          = "FACTORY_DIR"
	EnvSurface      = "FACTORY_SURFACE"
	EnvEnv          = "FACTORY_ENV"
	EnvTracker      = "FACTORY_TRACKER"
	EnvTask         = "FACTORY_TASK"
	EnvNode         = "FACTORY_NODE"
	EnvStage        = "FACTORY_STAGE"
	EnvRunID        = "FACTORY_RUN_ID"
	EnvBranch       = "FACTORY_BRANCH"
	EnvSkillsDir    = "FACTORY_SKILLS_DIR"
	EnvAskSocket    = "FACTORY_ASK_SOCKET"
	EnvReportSocket = "FACTORY_REPORT_SOCKET"
	EnvEvent        = "FACTORY_EVENT"
	EnvWorkDir      = "FACTORY_WORKDIR"
	EnvCheckout     = "FACTORY_CHECKOUT"
	EnvReports      = "FACTORY_REPORTS"
	EnvSeen         = "FACTORY_SEEN_COMMENT"
)

// RunEnv is the run binding the FACTORY_* variables carry. Stage is the stage the run launched in.
// Event is the JSON of the event that started a run without a task (RenderStartEvent). WorkDir is
// Workspace.WorkDir, and Checkout is "container" when the repositories were cloned inside the container.
// Reports is the file where `factory outcome` and `factory do` record what the agent reported (RunReport);
// with a ReportSocket the driver writes it.
// AskSocket takes `factory ask`. ReportSocket is set where the agent cannot reach the tracker itself, and
// takes `factory outcome` and `factory do`; both are the socket ServeRun listens on. Seen is RunMeta.Seen.
type RunEnv struct {
	Dir, Surface, Env, Tracker, Task, Node, Stage, RunID, Branch, SkillsDir, AskSocket, ReportSocket, Event, WorkDir, Checkout, Reports, Seen string
}

func (r *RunEnv) fields() map[string]*string {
	return map[string]*string{
		EnvDir: &r.Dir, EnvSurface: &r.Surface, EnvEnv: &r.Env, EnvTracker: &r.Tracker, EnvTask: &r.Task,
		EnvNode: &r.Node, EnvStage: &r.Stage, EnvRunID: &r.RunID, EnvBranch: &r.Branch,
		EnvSkillsDir: &r.SkillsDir, EnvAskSocket: &r.AskSocket, EnvReportSocket: &r.ReportSocket, EnvEvent: &r.Event,
		EnvWorkDir: &r.WorkDir, EnvCheckout: &r.Checkout, EnvReports: &r.Reports, EnvSeen: &r.Seen,
	}
}

// Apply sets the variable of every non-empty field in env, so a partial binding keeps the rest of env.
func (r RunEnv) Apply(env map[string]string) {
	for k, v := range r.fields() {
		if *v != "" {
			env[k] = *v
		}
	}
}

// ReadRunEnv reads the run binding through getenv (os.Getenv, or a lookup in a command's env map).
func ReadRunEnv(getenv func(string) string) RunEnv {
	var r RunEnv
	for k, v := range r.fields() {
		*v = getenv(k)
	}
	return r
}
