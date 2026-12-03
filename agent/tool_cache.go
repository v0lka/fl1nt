package agent

import "github.com/v0lka/fl1nt/memory"

// The tool-result cache and its hash helpers moved to fl1nt/memory together
// with the ContextWindow: the cache is the recovery path for evicted tool
// results and truncation nudges, and the memory domain owns the Step model
// that carries CacheHash. The aliases below preserve the historical
// agent.ToolResultCache spellings for hosts and the executor.

// ToolResultCache caches raw tool outputs keyed by a git-style SHORT hash.
type ToolResultCache = memory.ToolResultCache

// ToolResultCacheEntry holds a cached tool output with metadata.
type ToolResultCacheEntry = memory.ToolResultCacheEntry

// ToolCacheMeta carries file/metadata extracted by the executor at cache time.
type ToolCacheMeta = memory.ToolCacheMeta

// NewToolResultCache creates a new cache with the given default MCP TTL.
var NewToolResultCache = memory.NewToolResultCache

// ComputeToolResultHash returns the hex-encoded SHA256 hash for a tool result.
var ComputeToolResultHash = memory.ComputeToolResultHash

// ComputeFileBackedHash returns the hex-encoded SHA256 hash for a file-backed
// cache entry.
var ComputeFileBackedHash = memory.ComputeFileBackedHash
