//go:build !windows

package main

import "fmt"

// openAppWindow 在非 Windows 平台上沒有實作。
// WebView2 是 Windows 專屬的，其他平台請用 -browser 模式。
func openAppWindow(url, title string) error {
	return fmt.Errorf("這個平台不支援原生視窗，請改用 -browser")
}
