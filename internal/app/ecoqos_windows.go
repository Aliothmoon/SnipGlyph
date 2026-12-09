//go:build windows

package app

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	processPowerThrottling             = 4
	processPowerThrottlingCurrentVer   = 1
	processPowerThrottlingExecutionSpd = 0x1
)

type processPowerThrottlingState struct {
	Version     uint32
	ControlMask uint32
	StateMask   uint32
}

var (
	kernel32Eco           = windows.NewLazySystemDLL("kernel32.dll")
	procSetProcessInfo    = kernel32Eco.NewProc("SetProcessInformation")
	procSetWorkingSetSize = kernel32Eco.NewProc("SetProcessWorkingSetSize")
)

// ApplyEcoQoS enables or disables Windows 11 Efficiency Mode (EcoQoS) for the current process.
// Gracefully no-ops on older Windows versions lacking ProcessPowerThrottling support.
func ApplyEcoQoS(enable bool) error {
	if err := procSetProcessInfo.Find(); err != nil {
		return nil
	}
	state := processPowerThrottlingState{
		Version:     processPowerThrottlingCurrentVer,
		ControlMask: processPowerThrottlingExecutionSpd,
	}
	if enable {
		state.StateMask = processPowerThrottlingExecutionSpd
	}
	h := windows.CurrentProcess()
	r1, _, err := procSetProcessInfo.Call(
		uintptr(h),
		uintptr(processPowerThrottling),
		uintptr(unsafe.Pointer(&state)),
		unsafe.Sizeof(state),
	)
	if r1 == 0 {
		return err
	}
	return nil
}

// TrimWorkingSet gently hints Windows to page out cold working-set pages while idle.
func TrimWorkingSet() {
	if err := procSetWorkingSetSize.Find(); err != nil {
		return
	}
	h := windows.CurrentProcess()
	negOne := ^uintptr(0)
	_, _, _ = procSetWorkingSetSize.Call(uintptr(h), negOne, negOne)
}
