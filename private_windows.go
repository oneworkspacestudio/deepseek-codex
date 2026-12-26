//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"unsafe"

	"golang.org/x/sys/windows"
)

func saveSecret(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	defer clear(data)
	cipher, err := dpapi(data, true)
	if err != nil {
		return err
	}
	return writeFile(path, cipher)
}

func readSecret(path string, v any) error {
	cipher, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	data, err := dpapi(cipher, false)
	if err != nil {
		return err
	}
	defer clear(data)
	return json.Unmarshal(data, v)
}

func dpapi(input []byte, encrypt bool) ([]byte, error) {
	if len(input) == 0 || len(input) > 1<<20 {
		return nil, errors.New("invalid private setting")
	}
	in := windows.DataBlob{Size: uint32(len(input)), Data: &input[0]}
	var out windows.DataBlob
	var err error
	if encrypt {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(out.Data))))
	raw := unsafe.Slice(out.Data, out.Size)
	result := append([]byte(nil), raw...)
	clear(raw)
	return result, nil
}

func processTree(cmd *exec.Cmd) (func(), error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	closeJob := func() { windows.CloseHandle(job) }
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	if err != nil {
		closeJob()
		return nil, err
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		closeJob()
		return nil, err
	}
	defer windows.CloseHandle(h)
	if err = windows.AssignProcessToJobObject(job, h); err != nil {
		closeJob()
		return nil, err
	}
	return closeJob, nil
}
