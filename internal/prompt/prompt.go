// Package prompt asks for input on the command line.
package prompt

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
)

// NewPassword reads a new password twice, hiding it where the terminal allows.
func NewPassword() (string, error) {
	hidden := false
	if runtime.GOOS != "windows" {
		hidden = stty("-echo") == nil
	}
	if hidden {
		interrupted := make(chan os.Signal, 1)
		signal.Notify(interrupted, os.Interrupt, syscall.SIGTERM)
		go func() {
			if _, ok := <-interrupted; ok {
				stty("echo")
				os.Exit(1)
			}
		}()
		defer func() {
			signal.Stop(interrupted)
			close(interrupted)
			stty("echo")
		}()
	} else {
		fmt.Println("Note: the password will be visible as you type.")
	}

	in := bufio.NewReader(os.Stdin)
	read := func(question string) (string, error) {
		fmt.Print(question)
		line, err := in.ReadString('\n')
		if hidden {
			fmt.Println()
		}
		if err != nil && !(errors.Is(err, io.EOF) && line != "") {
			return "", fmt.Errorf("read password: %w", err)
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	first, err := read("New password: ")
	if err != nil {
		return "", err
	}
	second, err := read("Repeat password: ")
	if err != nil {
		return "", err
	}
	if first != second {
		return "", errors.New("the passwords do not match")
	}
	return first, nil
}

func stty(arg string) error {
	cmd := exec.Command("stty", arg)
	cmd.Stdin = os.Stdin
	return cmd.Run()
}
