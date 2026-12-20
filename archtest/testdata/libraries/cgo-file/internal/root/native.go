package root

// int cores(void) { return 1; }
import "C"

// Cores is the number of cores, asked of C.
func Cores() int { return int(C.cores()) }
