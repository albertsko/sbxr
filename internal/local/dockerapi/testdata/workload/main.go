package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"time"
)

const (
	oneshotOutput = "SBXR_DOCKERAPI_RUN_OK"
	readyOutput   = "SBXR_DOCKERAPI_STREAM_READY"
	followOutput  = "SBXR_DOCKERAPI_LOGS_FOLLOW"
	attachPrefix  = "SBXR_DOCKERAPI_ATTACH:"
	execMarker    = "/exec-ok"
)

func main() {
	if err := run(); err != nil {
		panic(err)
	}
}

func run() error {
	if len(os.Args) != 2 {
		return errors.New("usage: workload <oneshot|stream|logs|mark|check>")
	}

	switch os.Args[1] {
	case "oneshot":
		fmt.Println(oneshotOutput)
	case "stream":
		return stream()
	case "logs":
		fmt.Println(readyOutput)
		time.Sleep(2 * time.Second)
		fmt.Println(followOutput)
	case "mark":
		if err := os.WriteFile(execMarker, []byte(oneshotOutput), 0o600); err != nil {
			return fmt.Errorf("write exec marker: %w", err)
		}
	case "check":
		marker, err := os.ReadFile(execMarker)
		if err != nil {
			return fmt.Errorf("read exec marker: %w", err)
		}

		if string(marker) != oneshotOutput {
			return fmt.Errorf("exec marker = %q, want %q", marker, oneshotOutput)
		}
	default:
		return fmt.Errorf("unknown mode %q", os.Args[1])
	}

	return nil
}

func stream() error {
	fmt.Println(readyOutput)

	scanner := bufio.NewScanner(os.Stdin)
	if scanner.Scan() {
		fmt.Println(attachPrefix + scanner.Text())
	}

	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read stdin: %w", err)
	}

	return nil
}
