package models

import "testing"

func TestBenchmarkScope_Normalize(t *testing.T) {
	cases := []struct {
		name string
		in   BenchmarkScope
		want BenchmarkScope
	}{
		{"zero value is hashcat gpu", BenchmarkScope{}, BenchmarkScope{Engine: BinaryTypeHashcat, Compute: ComputeGPU}},
		{"empty compute defaults to gpu", BenchmarkScope{Engine: BinaryTypeJohn}, BenchmarkScope{Engine: BinaryTypeJohn, Compute: ComputeGPU}},
		{"empty engine defaults to hashcat", BenchmarkScope{Compute: ComputeCPU}, BenchmarkScope{Engine: BinaryTypeHashcat, Compute: ComputeCPU}},
		{"set values are kept", BenchmarkScope{Engine: BinaryTypeJohn, Compute: ComputeCPU}, BenchmarkScope{Engine: BinaryTypeJohn, Compute: ComputeCPU}},
	}
	for _, tc := range cases {
		if got := tc.in.Normalize(); got != tc.want {
			t.Errorf("%s: Normalize(%+v) = %+v, want %+v", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestHashcatScope(t *testing.T) {
	s := HashcatScope()
	if s.Engine != BinaryTypeHashcat || s.Compute != ComputeGPU {
		t.Fatalf("HashcatScope() = %+v, want {hashcat gpu}", s)
	}
	if !s.IsHashcat() || !(BenchmarkScope{}).IsHashcat() {
		t.Fatal("HashcatScope and the zero value must both report IsHashcat")
	}
	if (BenchmarkScope{Engine: BinaryTypeJohn, Compute: ComputeCPU}).IsHashcat() {
		t.Fatal("a john scope must not report IsHashcat")
	}
}
