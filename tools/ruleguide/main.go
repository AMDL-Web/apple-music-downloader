// Command ruleguide publishes the agent guide and versioned JSON Schema.
package main

import (
	"flag"
	"log"
	"os"
	"path/filepath"

	"amdl/internal/outputrule"
)

func main() {
	out := flag.String("out", "docs", "documentation directory")
	flag.Parse()
	for name, content := range map[string][]byte{
		"processing-rules-ai.md":       []byte(outputrule.Guide()),
		"processing-rules.schema.json": append(outputrule.Schema(), '\n'),
	} {
		if err := os.WriteFile(filepath.Join(*out, name), content, 0644); err != nil {
			log.Fatal(err)
		}
	}
}
