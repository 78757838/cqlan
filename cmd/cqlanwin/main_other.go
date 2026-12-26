//go:build !windows

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "CQ-LAN Windows 客户端只能在 Windows 上构建和运行")
	os.Exit(1)
}
