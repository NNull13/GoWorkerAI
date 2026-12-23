package hub

import "time"

// testWait bounds how long a test waits for something that should happen. A
// passing test stops waiting as soon as it happens, so the bound only matters
// on a loaded machine, where a short one fails tests that are correct.
const testWait = 30 * time.Second
