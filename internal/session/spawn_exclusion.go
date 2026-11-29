package session

// Spawn exclusion for callers outside this package that must decide on an
// instance while no start or restart can spawn it: the conditional archive of
// a gone worker (#3135) judges "gone" and writes the archive under this lock,
// so a Start, StartWithMessage or restart can neither run in between nor have
// run unnoticed (each bumps the spawn generation before it releases).

// SpawnGeneration returns the instance's spawn generation. Take it before
// judging the instance; SpawnedSince with that value then reports any spawn
// that completed since.
func SpawnGeneration(instanceID string) uint64 { return spawnGenerationSnapshot(instanceID) }

// SpawnedSince reports whether a spawn completed after the generation
// SpawnGeneration returned.
func SpawnedSince(instanceID string, generation uint64) bool {
	return spawnedSince(instanceID, generation)
}

// AcquireInstanceSpawnLock takes the cross-process per-instance spawn lock
// that Start, StartWithMessage and restart hold while they spawn. It waits up
// to the spawn lock budget. The caller must call the returned release.
func AcquireInstanceSpawnLock(instanceID string) (func(), error) {
	return acquireInstanceSpawnLock(instanceID)
}
