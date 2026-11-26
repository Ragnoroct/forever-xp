//go:build setupdemo

package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

type shellObject struct {
	methods *[21]uintptr
}

func chooseWoWFolder(owner uintptr) (string, error) {
	// CLSID_FileOpenDialog and IID_IFileOpenDialog.
	class := syscall.GUID{Data1: 0xdc1c5a9c, Data2: 0xe88a, Data3: 0x4dde, Data4: [8]byte{0xa5, 0xa1, 0x60, 0xf8, 0x2a, 0x20, 0xae, 0xf7}}
	contract := syscall.GUID{Data1: 0xd57c7288, Data2: 0xd4ad, Data3: 0x4768, Data4: [8]byte{0xbe, 0x02, 0x9d, 0x96, 0x95, 0x32, 0xd9, 0x60}}
	var picker *shellObject
	result, _, _ := ole32.NewProc("CoCreateInstance").Call(
		uintptr(unsafe.Pointer(&class)), 0, 1, uintptr(unsafe.Pointer(&contract)), uintptr(unsafe.Pointer(&picker)))
	if int32(result) < 0 {
		return "", fmt.Errorf("create folder picker: 0x%x", uint32(result))
	}
	self := uintptr(unsafe.Pointer(picker))
	defer syscall.SyscallN(picker.methods[2], self) // IUnknown::Release.
	const pickFolders = 0x20 | 0x40 | 0x800         // Folders, filesystem, existing paths.
	result, _, _ = syscall.SyscallN(picker.methods[9], self, pickFolders)
	if int32(result) < 0 {
		return "", fmt.Errorf("configure folder picker: 0x%x", uint32(result))
	}
	syscall.SyscallN(picker.methods[17], self, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("Choose the WoW Forever folder"))))
	result, _, _ = syscall.SyscallN(picker.methods[3], self, owner)
	if uint32(result) == 0x800704c7 { // HRESULT_FROM_WIN32(ERROR_CANCELLED).
		return "", nil
	}
	if int32(result) < 0 {
		return "", fmt.Errorf("show folder picker: 0x%x", uint32(result))
	}
	var folder *shellObject
	result, _, _ = syscall.SyscallN(picker.methods[20], self, uintptr(unsafe.Pointer(&folder)))
	if int32(result) < 0 {
		return "", fmt.Errorf("get selected folder: 0x%x", uint32(result))
	}
	folderHandle := uintptr(unsafe.Pointer(folder))
	defer syscall.SyscallN(folder.methods[2], folderHandle)
	var path *uint16
	result, _, _ = syscall.SyscallN(folder.methods[5], folderHandle, 0x80058000, uintptr(unsafe.Pointer(&path)))
	if int32(result) < 0 {
		return "", fmt.Errorf("read selected folder: 0x%x", uint32(result))
	}
	defer ole32.NewProc("CoTaskMemFree").Call(uintptr(unsafe.Pointer(path)))
	length, _, _ := kernel32.NewProc("lstrlenW").Call(uintptr(unsafe.Pointer(path)))
	return syscall.UTF16ToString(unsafe.Slice(path, int(length))), nil
}
