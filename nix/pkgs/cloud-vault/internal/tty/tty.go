package tty

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"
)

// Prompter handles interactive prompts over a controlling terminal.
type Prompter interface {
	ReadLine(prompt string) (string, error)
	ReadSecret(prompt string) (string, error)
}

// PrompterImpl reads interactive prompts directly from /dev/tty so stdout
// remains clean for child commands and pipelines.
type PrompterImpl struct{}

// ReadLine displays prompt on /dev/tty and returns the trimmed line.
func (PrompterImpl) ReadLine(prompt string) (string, error) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", fmt.Errorf("open /dev/tty: %w", err)
	}
	defer f.Close()

	if _, err := fmt.Fprint(f, prompt); err != nil {
		return "", err
	}
	line, err := bufio.NewReader(f).ReadString('\n')
	if err != nil && len(line) == 0 {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// ReadSecret displays prompt on /dev/tty with echo disabled and returns the input.
func (PrompterImpl) ReadSecret(prompt string) (string, error) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", fmt.Errorf("open /dev/tty: %w", err)
	}
	defer f.Close()

	if _, err := fmt.Fprint(f, prompt); err != nil {
		return "", err
	}
	raw, err := term.ReadPassword(int(f.Fd()))
	_, _ = fmt.Fprintln(f)
	if err != nil {
		return "", err
	}
	val := strings.TrimSpace(string(raw))
	clear(raw)
	return val, nil
}
