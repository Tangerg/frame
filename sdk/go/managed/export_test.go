package managed

type ControlForTest = runnerControl

var RunnerAttemptForTest = runnerAttempt

func SupervisorForTest(control runnerControl) *Supervisor { return &Supervisor{control: control} }
func ControlOfTestSupervisor(s *Supervisor) runnerControl { return s.control }
