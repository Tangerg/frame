package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"runtime"
	"strings"
)

func main() {
	var request string
	if err := json.NewDecoder(os.Stdin).Decode(&request); err != nil {
		os.Exit(2)
	}
	operation, parameter, _ := strings.Cut(request, ":")
	result := strings.ToLower(request)
	switch operation {
	case "file":
		data, err := os.ReadFile(parameter)
		result = "file denied"
		if err == nil {
			result = string(data)
		}
	case "network":
		connection, err := net.Dial("tcp", parameter)
		result = "network denied"
		if err == nil {
			_ = connection.Close()
			result = "network reachable"
		}
	case "environment":
		result = "environment empty"
		if inherited := os.Getenv(parameter); inherited != "" {
			result = inherited
		}
	case "memory":
		data := make([]byte, 128<<20)
		for index := range data {
			data[index] = byte(index)
		}
		runtime.KeepAlive(data)
	case "loop":
		for {
		}
	case "output":
		result = strings.Repeat("oversized", 256)
	case "failure":
		_ = os.Stderr.Truncate(0)
		fmt.Fprintln(os.Stderr, "the command fails on request")
		os.Exit(3)
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		os.Exit(4)
	}
}
