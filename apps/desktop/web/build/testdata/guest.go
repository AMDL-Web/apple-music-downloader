package main

import (
	"fmt"
	"strings"
)

func work(in string) (out string) {
	defer func() {
		if err := recover(); err != nil {
			out = fmt.Sprint(err)
		}
	}()
	if len(in) == 0 {
		panic("recovered")
	}
	return strings.ToUpper(in)
}

func main() {
	done := make(chan string)
	go func() { done <- work("新しい曲 side A") + " " + work("") }()
	fmt.Println(<-done)
}
