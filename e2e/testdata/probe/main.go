// Command probe records a value on the installed disk without a shell or libc.
package main

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "credential" {
		credential(os.Args[2])
		return
	}

	if len(os.Args) == 3 && os.Args[1] == "stream" {
		stream(os.Args[2])
		return
	}

	if len(os.Args) == 3 && os.Args[1] == "relay" {
		relay(os.Args[2])
		return
	}

	if len(os.Args) == 3 && os.Args[1] == "network" && os.Args[2] == "echo" {
		network()
		return
	}

	if len(os.Args) == 2 {
		if err := os.WriteFile("/marker", []byte(os.Args[1]), 0o600); err != nil { //nolint:gosec // The argument supplies file contents, never the path.
			panic(err)
		}
	}

	data, err := os.ReadFile("/marker")
	if err != nil {
		panic(err)
	}

	fmt.Println(string(data))
}

func stream(mode string) {
	switch mode {
	case "pipe":
		if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
			panic(err)
		}

		fmt.Fprintln(os.Stderr, "diagnostic")
		os.Exit(42)
	case "tty":
		width, height, err := term.GetSize(int(os.Stdin.Fd()))
		if err != nil {
			panic(err)
		}

		fmt.Printf("%dx%d\n", width, height)
	case "signal":
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGUSR1)
		fmt.Println("ready")
		<-sigs
		fmt.Println("received")
	}
}
