package main

import (
	"fmt"
	"os"
	"unsafe"

	"orin-player/libav"
)

func main() {
	if !libav.Enabled() {
		fmt.Println("LIBRAV DISABLED (DLLs not loaded)")
		os.Exit(1)
	}
	fmt.Println("libav enabled")

	files := os.Args[1:]
	if len(files) == 0 {
		files = []string{"sample.flac", "sample.wav", "sample.aac"}
	}
	for _, f := range files {
		fmt.Println("=== ", f)
		d, err := libav.Open(f)
		if err != nil {
			fmt.Println("  OPEN ERROR:", err)
			continue
		}
		info := d.Info()
		fmt.Printf("  Info: rate=%d ch=%d bits=%d dur=%.4fs\n",
			info.SampleRate, info.Channels, info.BitsPerSample, info.DurationSec)

		// Decode ~50KB from the start.
		buf := make([]byte, 65536)
		n1, _ := d.ReadInto(unsafe.Pointer(&buf[0]), 65536)
		fmt.Printf("  Decoded %d bytes from start\n", n1)

		// Seek to 1.5s and decode again.
		fmt.Printf("  Seeking to 1.5s: %v\n", d.Seek(1.5))
		n2, _ := d.ReadInto(unsafe.Pointer(&buf[0]), 65536)
		fmt.Printf("  Decoded %d bytes after seek\n", n2)

		// Drain fully to ensure no hang.
		total := 0
		for {
			n, err := d.ReadInto(unsafe.Pointer(&buf[0]), 65536)
			if n > 0 {
				total += n
			}
			if err != nil {
				fmt.Printf("  Drained to end: extra %d bytes (%v)\n", total, err)
				break
			}
		}
		d.Close()
	}
}
