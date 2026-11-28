/*
   Copyright The containerd Authors.

   Licensed under the Apache License, Version 2.0 (the "License");
   you may not use this file except in compliance with the License.
   You may obtain a copy of the License at

       http://www.apache.org/licenses/LICENSE-2.0

   Unless required by applicable law or agreed to in writing, software
   distributed under the License is distributed on an "AS IS" BASIS,
   WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
   See the License for the specific language governing permissions and
   limitations under the License.

   Modified by the sbxr authors in 2026. Adapted from containerd/nerdbox
   internal/vm/libkrun/krun.go at commit 1489d09ba60d5b204246b9ed3caf8dfbf33c1e55.
*/

package vmm

import (
	"reflect"
	"slices"
	"strings"
	"unsafe"
)

type symbols struct {
	CreateCtx                       func() int32                                                                                   `symbol:"krun_create_ctx" os:"darwin,linux"`
	FreeCtx                         func(ctxID uint32) int32                                                                       `symbol:"krun_free_ctx" os:"darwin,linux"`
	SetVMConfig                     func(ctxID uint32, cpus uint8, memoryMiB uint32) int32                                         `symbol:"krun_set_vm_config" os:"darwin,linux"`
	SetKernel                       func(ctxID uint32, path string, format uint32, initramfs unsafe.Pointer, cmdline string) int32 `symbol:"krun_set_kernel" os:"darwin,linux"`
	AddDisk                         func(ctxID uint32, blockID, path string, readOnly bool) int32                                  `symbol:"krun_add_disk" os:"darwin,linux"`
	AddNetUnixgram                  func(ctxID uint32, path unsafe.Pointer, fd int32, mac *byte, features, flags uint32) int32     `symbol:"krun_add_net_unixgram" os:"darwin,linux"`
	DisableImplicitVsock            func(ctxID uint32) int32                                                                       `symbol:"krun_disable_implicit_vsock" os:"darwin,linux"`
	AddVsock                        func(ctxID uint32, tsiFeatures uint32) int32                                                   `symbol:"krun_add_vsock" os:"darwin,linux"`
	AddVsockPort                    func(ctxID, port uint32, path string, listen bool) int32                                       `symbol:"krun_add_vsock_port2" os:"darwin,linux"`
	SetConsoleOutput                func(ctxID uint32, path string) int32                                                          `symbol:"krun_set_console_output" os:"darwin,linux"`
	SetBalloonFreePageReportingMode func(ctxID, mode uint32) int32                                                                 `symbol:"krun_set_balloon_free_page_reporting_mode" os:"darwin,linux"`
	GetShutdownEventFD              func(ctxID uint32) int32                                                                       `symbol:"krun_get_shutdown_eventfd" os:"darwin"`
	StartEnter                      func(ctxID uint32) int32                                                                       `symbol:"krun_start_enter" os:"darwin,linux"`
}

type symbolField struct {
	index int
	name  string
}

func requiredSymbolFields(goos string) []symbolField {
	symbolType := reflect.TypeFor[symbols]()

	fields := make([]symbolField, 0, symbolType.NumField())
	for i := range symbolType.NumField() {
		field := symbolType.Field(i)
		if !slices.Contains(strings.Split(field.Tag.Get("os"), ","), goos) {
			continue
		}

		fields = append(fields, symbolField{index: i, name: field.Tag.Get("symbol")})
	}

	return fields
}
