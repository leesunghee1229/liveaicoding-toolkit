package logging

import (
	"fmt"
	"time"
)

// Info prints a timestamped informational log line shared across ai-toolkit packages.
func Info(format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	fmt.Printf("[%s] INFO:  %s\n", time.Now().Format("2006-01-02 15:04:05"), msg)
}

// Error prints a timestamped error log line shared across ai-toolkit packages.
func Error(format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	fmt.Printf("[%s] ERROR: %s\n", time.Now().Format("2006-01-02 15:04:05"), msg)
}

// Debug prints a timestamped debug log line shared across ai-toolkit packages.
func Debug(format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	fmt.Printf("[%s] DEBUG: %s\n", time.Now().Format("2006-01-02 15:04:05"), msg)
}
