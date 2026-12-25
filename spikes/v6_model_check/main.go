package main

import (
	"fmt"
	"os"
)

func main() {
	os.Exit(run(os.Getenv, os.Stderr))
}

func run(getenv func(string) string, stderr interface{ Write([]byte) (int, error) }) int {
	cfg, err := LoadModelConfig(getenv)
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 2
	}
	// 环境已配置时也不得在后续检查接入前宣称通过。
	fmt.Fprintf(stderr, "v6_model_check: %s；结构化意图与手册起草检查尚未完成，拒绝假装通过\n", cfg.PublicSummary())
	return 1
}
