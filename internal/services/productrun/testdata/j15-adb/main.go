// J15 controlled ADB executable. It never connects to an Android device.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const journalMaxBytes = 1 << 20

func main() {
	if run(os.Args[1:]) != nil {
		fmt.Fprintln(os.Stderr, "controlled ADB command failed")
		os.Exit(1)
	}
}
func run(args []string) error {
	executable, e := os.Executable()
	if e != nil {
		return e
	}
	raw, e := os.ReadFile(executable + ".json")
	if e != nil {
		return e
	}
	var cfg struct {
		Serials []string `json:"serials"`
	}
	if e = json.Unmarshal(raw, &cfg); e != nil {
		return e
	}
	command := strings.Join(args, " ")
	switch command {
	case "version":
		fmt.Println("Android Debug Bridge version 1.0.41")
		return nil
	case "devices -l":
		fmt.Println("List of devices attached")
		for _, s := range cfg.Serials {
			fmt.Printf("%s device product:test model:J15 device:controlled\n", s)
		}
		return nil
	}
	if len(args) < 3 || args[0] != "-s" || !slices.Contains(cfg.Serials, args[1]) {
		return fmt.Errorf("selection")
	}
	serial := args[1]
	args = args[2:]
	command = strings.Join(args, " ")
	switch {
	case command == "shell -T getprop sys.boot_completed":
		fmt.Println("1")
	case command == "shell -T dumpsys window displays":
		fmt.Println("Display: mDisplayId=0\n  init=1080x2400 cur=1080x2400")
	case strings.HasPrefix(command, "shell -T mkdir -m 700 /data/local/tmp/a2matex-"), strings.HasPrefix(command, "shell -T uiautomator dump /data/local/tmp/a2matex-"), strings.HasPrefix(command, "shell -T rm -f /data/local/tmp/a2matex-"), strings.HasPrefix(command, "shell -T rmdir /data/local/tmp/a2matex-"):
	case strings.HasPrefix(command, "exec-out cat /data/local/tmp/a2matex-"):
		fmt.Print(`<hierarchy><node resource-id="com.a2matex.test:id/value" text="`)
		_ = xml.EscapeText(os.Stdout, []byte("ready-"+serial))
		fmt.Print(`" bounds="[0,0][500,500]" visible-to-user="true"/></hierarchy>`)
	case strings.HasPrefix(command, "shell -T input "):
		// One file per serial: commands for a single execution are sequential. Store
		// only a digest, never text, coordinates, selectors or a real device serial.
		sum := sha256.Sum256([]byte(serial))
		path := filepath.Join(filepath.Dir(executable), hex.EncodeToString(sum[:])+".journal")
		if info, e := os.Stat(path); e == nil && info.Size() >= journalMaxBytes {
			return fmt.Errorf("journal capacity")
		}
		f, e := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if e != nil {
			return e
		}
		defer f.Close()
		digest := sha256.Sum256([]byte(command))
		_, e = f.WriteString(hex.EncodeToString(digest[:]) + "\n")
		return e
	default:
		return fmt.Errorf("unsupported")
	}
	return nil
}
