package runner

import (
	"errors"
	"os/exec"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const supportsWindowsJobs = true
const jobObservationInterval = 25 * time.Millisecond

type windowsJob struct {
	handle   windows.Handle
	assigned bool
}

func createWindowsJob() (processGroup, error) {
	handle, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(handle, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	runtime.KeepAlive(&limits)
	if err != nil {
		return nil, errors.Join(err, windows.CloseHandle(handle))
	}
	return &windowsJob{handle: handle}, nil
}

func (j *windowsJob) start(command *exec.Cmd) error {
	// A suspended child joins the job before it can start a descendant.
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	if err := command.Start(); err != nil {
		return err
	}
	var assignErr error
	err := command.Process.WithHandle(func(handle uintptr) {
		assignErr = windows.AssignProcessToJobObject(j.handle, windows.Handle(handle))
	})
	if err := errors.Join(err, assignErr); err != nil {
		return err
	}
	j.assigned = true
	return resumeInitialThread(uint32(command.Process.Pid))
}

func resumeInitialThread(pid uint32) (err error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, windows.CloseHandle(snapshot)) }()
	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for nextErr := windows.Thread32First(snapshot, &entry); nextErr == nil; nextErr = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			return err
		}
		previous, resumeErr := windows.ResumeThread(thread)
		if resumeErr == nil && previous != 1 {
			resumeErr = errors.New("runner: the first thread of the process was not suspended once")
		}
		return errors.Join(resumeErr, windows.CloseHandle(thread))
	}
	return errors.New("runner: the process has no thread to resume")
}

func (j *windowsJob) kill(command *exec.Cmd) error {
	if !j.assigned {
		return directChild{}.kill(command)
	}
	return windows.TerminateJobObject(j.handle, 1)
}

type jobAccounting struct {
	totalUserTime, totalKernelTime, periodUserTime, periodKernelTime int64
	pageFaults, totalProcesses, activeProcesses, terminated          uint32
}

func (j *windowsJob) awaitEmpty() error {
	if !j.assigned {
		return directChild{}.awaitEmpty()
	}
	ticker := time.NewTicker(jobObservationInterval)
	defer ticker.Stop()
	for {
		var accounting jobAccounting
		err := windows.QueryInformationJobObject(j.handle, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&accounting)), uint32(unsafe.Sizeof(accounting)), nil)
		runtime.KeepAlive(&accounting)
		if err != nil || accounting.activeProcesses == 0 {
			return err
		}
		<-ticker.C
	}
}

func (j *windowsJob) conclusion() string {
	if !j.assigned {
		return directChild{}.conclusion()
	}
	return "the process and its job ended"
}

func (j *windowsJob) remove() error { return windows.CloseHandle(j.handle) }
