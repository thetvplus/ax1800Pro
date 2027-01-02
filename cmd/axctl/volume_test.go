package main

import (
	"encoding/binary"
	"testing"
)

func TestPrimaryDataBinding(t *testing.T) {
	const info = "PARTN=24\nPARTNAME=primary\nPARTUUID=965c269b-73a8-4596-929f-f392c99484cb\n"
	sb := make([]byte, 1024)
	binary.LittleEndian.PutUint16(sb[56:], 0xef53)
	sb[104] = 1
	id, ok := primaryIdentity("jdcloud,re-ss-01", info, "4810752", "114972637", sb)
	if !ok || id.PartUUID == "" || id.UUID == "" {
		t.Fatal("expected a data identity")
	}
	for _, v := range [][4]string{
		{"other", info, "4810752", "114972637"},
		{"jdcloud,re-ss-01", "PARTNAME=primary", "4810752", "114972637"},
		{"jdcloud,re-ss-01", "PARTN=18\nPARTNAME=rootfs\nPARTUUID=" + id.PartUUID, "4810752", "114972637"},
		{"jdcloud,re-ss-01", info, "4810753", "114972637"},
		{"jdcloud,re-ss-01", info, "4810752", "114972638"},
	} {
		if _, ok := primaryIdentity(v[0], v[1], v[2], v[3], sb); ok {
			t.Fatal("unexpected data partition accepted")
		}
	}
	for _, index := range []int{104, 56} {
		sb[index]++
		if next, ok := primaryIdentity("jdcloud,re-ss-01", info, "4810752", "114972637", sb); ok && next == id {
			t.Fatal("changed filesystem matched old identity")
		}
		sb[index]--
	}
}

func TestOccupiedDataMount(t *testing.T) {
	if !mountAvailable("1 0 179:18 / /overlay rw - ext4 /dev/root rw", "179:24") {
		t.Fatal("unrelated mount blocks data")
	}
	for _, line := range []string{
		"1 0 179:24 / /mnt/other rw - ext4 /dev/alias rw",
		"1 0 179:18 / /mnt/axdata rw - ext4 /dev/root rw",
		"1 0 179:18 / /mnt/axdata/child rw - ext4 /dev/root rw",
		"",
	} {
		if mountAvailable(line, "179:24") {
			t.Fatal("occupied or unknown mount allowed")
		}
	}
}
