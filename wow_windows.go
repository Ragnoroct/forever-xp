package main

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"
)

var queryFullProcessImageName = syscall.NewLazyDLL("kernel32.dll").NewProc("QueryFullProcessImageNameW")

func runningWoW() ([]string, error) {
	handle, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("list running processes: %w", err)
	}
	defer syscall.CloseHandle(handle)

	entry := syscall.ProcessEntry32{}
	entry.Size = uint32(unsafe.Sizeof(entry))
	var paths []string
	err = syscall.Process32First(handle, &entry)
	for ; err == nil; err = syscall.Process32Next(handle, &entry) {
		name := strings.ToLower(syscall.UTF16ToString(entry.ExeFile[:]))
		if name == "wow.exe" || name == "wow-64.exe" {
			paths = append(paths, processImagePath(entry.ProcessID))
		}
	}
	if !errors.Is(err, syscall.ERROR_NO_MORE_FILES) {
		return nil, fmt.Errorf("read running processes: %w", err)
	}
	return paths, nil
}

func processImagePath(pid uint32) string {
	const queryLimitedInformation = 0x1000
	handle, err := syscall.OpenProcess(queryLimitedInformation, false, pid)
	if err != nil {
		return ""
	}
	defer syscall.CloseHandle(handle)
	buffer := make([]uint16, 32768)
	size := uint32(len(buffer))
	ok, _, _ := queryFullProcessImageName.Call(uintptr(handle), 0,
		uintptr(unsafe.Pointer(&buffer[0])), uintptr(unsafe.Pointer(&size)))
	if ok == 0 {
		return ""
	}
	return syscall.UTF16ToString(buffer[:size])
}

func registeredInstallPaths() []string {
	const uninstall = `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\World of Warcraft`
	var paths []string
	for _, view := range []string{"/reg:32", "/reg:64"} {
		query := exec.Command("reg.exe", "query", uninstall, "/v", "InstallLocation", view)
		query.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
		out, err := query.Output()
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(out), "\n") {
			_, value, found := strings.Cut(line, "REG_SZ")
			if found {
				paths = append(paths, strings.TrimSpace(value))
			}
		}
	}
	return paths
}
