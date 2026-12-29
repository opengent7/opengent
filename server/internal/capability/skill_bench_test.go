package capability

import (
	"fmt"
	"testing"
)

func shuffleStringsDeterministic(s []string, seed int) {
	state := seed & 0x7fffffff
	for i := len(s) - 1; i > 0; i-- {
		state = (state*1103515245 + 12345) & 0x7fffffff
		j := (state >> 16) % (i + 1)
		s[i], s[j] = s[j], s[i]
	}
}

func makeFlatSkillDirs(n int) []string {
	dirs := make([]string, n)
	for i := range n {
		dirs[i] = fmt.Sprintf("skills/skill-%05d", i)
	}
	shuffleStringsDeterministic(dirs, 10+n)
	return dirs
}

func makeNestedCollectionSkillDirs(n int) []string {
	if n <= 0 {
		return nil
	}
	dirs := make([]string, 0, n)
	dirs = append(dirs, "pack")
	for i := 0; len(dirs) < n; i++ {
		base := fmt.Sprintf("pack/s-%05d", i)
		dirs = append(dirs, base)
		if len(dirs) < n {
			dirs = append(dirs, base+"/examples/sub")
		}
	}
	shuffleStringsDeterministic(dirs, 20+n)
	return dirs
}

func BenchmarkFilterSkillDirsFlat(b *testing.B) {
	for _, n := range []int{50, 500, 2000, 5000} {
		base := makeFlatSkillDirs(n)
		work := make([]string, len(base))
		b.Run(fmt.Sprintf("N=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				copy(work, base)
				got := filterSkillDirs(work)
				if len(got) != n {
					b.Fatalf("len(got) = %d, want %d", len(got), n)
				}
			}
		})
	}
}

func BenchmarkFilterSkillDirsNestedCollection(b *testing.B) {
	for _, n := range []int{50, 500, 2000, 5000} {
		base := makeNestedCollectionSkillDirs(n)
		work := make([]string, len(base))
		want := 1 + n/2
		b.Run(fmt.Sprintf("N=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				copy(work, base)
				got := filterSkillDirs(work)
				if len(got) != want {
					b.Fatalf("len(got) = %d, want %d", len(got), want)
				}
			}
		})
	}
}
