package tools

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	if RunBoundaryChildIfRequested() {
		return
	}
	if RunJobWorkerIfRequested() {
		return
	}
	if os.Getenv("TEST_PROGRAM_PRINT_ARG0") == "1" {
		fmt.Printf("arg0=%s\n", os.Args[0])
		os.Exit(0)
	}
	os.Exit(m.Run())
}
