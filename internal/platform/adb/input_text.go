package adb

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// Validate bounds text before either the ASCII or Unicode transport is selected.
func (c InputTextCommand) Validate() error {
	if len(c.Text) > constants.MaxAndroidInputTextLength {
		return inputTextError("text_too_long", fmt.Sprintf("Input Text supports up to %d UTF-8 bytes", constants.MaxAndroidInputTextLength))
	}
	if !utf8.ValidString(c.Text) {
		return inputTextError("invalid_utf8", "Input Text requires valid UTF-8 text")
	}
	for _, character := range c.Text {
		if unicode.IsControl(character) || unicode.Is(unicode.Zl, character) || unicode.Is(unicode.Zp, character) {
			return inputTextError("unsupported_character", "Input Text does not support control characters, tabs, or line breaks")
		}
	}
	if strings.Contains(c.Text, "%s") {
		return inputTextError("unsupported_percent_sequence", "Android treats %s as a space. Remove the literal %s sequence from the text")
	}
	return nil
}

func inputTextArgs(value string) []string {
	if (InputTextCommand{Text: value}).requiresIME() {
		return []string{"shell", "-T", "am", "broadcast", "--user", "current",
			"-p", constants.AndroidUnicodeIMEPackage, "-a", constants.AndroidUnicodeIMEAction,
			"--es", "msg", base64.StdEncoding.EncodeToString([]byte(value))}
	}
	quoted := "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
	return []string{"shell", "-T", "input", "text", quoted}
}

func (c InputTextCommand) requiresIME() bool {
	for i := range len(c.Text) {
		if c.Text[i] >= utf8.RuneSelf {
			return true
		}
	}
	return false
}

func (d *Dispatcher) inputUnicode(ctx context.Context, serial string, command InputTextCommand) error {
	args, _, err := commandArgs(command)
	if err != nil {
		return xerror.WithOperation("validate_command", err)
	}
	// Recheck each invocation: the user can change keyboards between node visits.
	probe, err := d.runDevice(ctx, serial, "check_unicode_keyboard",
		[]string{"shell", "-T", "settings", "--user", "current", "get", "secure", "default_input_method"},
		constants.ProcessOutputLimitBytes, 0)
	if err != nil {
		return err
	}
	selected := strings.TrimSpace(string(probe.Stdout))
	if selected != constants.AndroidUnicodeIME && selected != constants.AndroidUnicodeIMEFull {
		return &xerror.OperationError{Operation: "check_unicode_keyboard", Detail: "unicode_ime_not_selected",
			Err: xerror.CommandError{Code: constants.CommandInputUnsupported, Message: "Vietnamese and other Unicode text require ADB Keyboard to be installed and selected on this Android device. See the Input Text setup guide"}}
	}
	result, err := d.runDevice(ctx, serial, "dispatch_unicode_text", args, constants.ProcessOutputLimitBytes, 0)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(result.Stdout), "\n") {
		if strings.TrimSpace(line) == constants.AndroidBroadcastSuccess {
			return nil
		}
	}
	return &xerror.OperationError{Operation: "dispatch_unicode_text", Detail: "broadcast_unconfirmed",
		Err: xerror.CommandError{Code: constants.CommandFailed, Message: "Android did not confirm the Unicode text broadcast. Check that ADB Keyboard is active and the text field is focused"}}
}

func inputTextError(reason, message string) error {
	return &xerror.OperationError{
		Operation: "validate_input_text",
		Detail:    reason,
		Err:       xerror.CommandError{Code: constants.CommandInputUnsupported, Message: message},
	}
}
