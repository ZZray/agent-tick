package main

import (
	"context"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// 直接等启动工具的进程句柄。工具退出后，即使别的子进程仍持有 stdin
// 的写端，桥也能退出。使用句柄而非轮询 PID，避免 PID 复用。
func watchBridgeParent(cancel context.CancelFunc) {
	pid := os.Getppid()
	if pid <= 0 {
		return
	}
	parent, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err == windows.ERROR_INVALID_PARAMETER {
		cancel() // 打开句柄前已经退出
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "tick mcp：无法观察父进程，等待标准输入关闭", err)
		return
	}
	defer windows.CloseHandle(parent)
	if status, err := windows.WaitForSingleObject(parent, windows.INFINITE); err == nil && status == windows.WAIT_OBJECT_0 {
		cancel()
	}
}
