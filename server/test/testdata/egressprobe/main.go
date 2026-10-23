// Command og-egress-probe 是一致性测试镜像中的出站探测（M7-1）：以 agent 身份在实例内运行，到达时输出 REACHED，否则 BLOCKED。
// 只用于测试镜像（server/test 的 buildRuntimeTestImage）。
package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/opengent7/opengent/server/internal/provider/providertest/egressprobe"
)

func main() {
	if len(os.Args) < 4 {
		fmt.Fprintln(os.Stderr, egressprobe.ErrUsage)
		os.Exit(2)
	}
	port, err := strconv.Atoi(os.Args[3])
	if err != nil {
		fmt.Fprintln(os.Stderr, egressprobe.ErrUsage)
		os.Exit(2)
	}
	sni := ""
	if len(os.Args) > 4 && os.Args[4] != "-" {
		sni = os.Args[4]
	}
	reached, detail, err := egressprobe.ProbeDetail(context.Background(), os.Args[1], os.Args[2], port, sni)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	word := "BLOCKED"
	if reached {
		word = "REACHED"
	}
	// 第一个词是结果，其后是排障说明（一行）。
	fmt.Println(word, strings.ReplaceAll(detail, "\n", " "))
}
