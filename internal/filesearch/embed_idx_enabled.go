//go:build windows && embedidx

package filesearch

import _ "embed"

//go:embed embedded/snipglyph-idx.exe.gz
var embeddedIdxGZ []byte
