package root

func mustPositive(n int) int {
	if n <= 0 {
		panic("not positive")
	}
	return n
}
