// Package protoexamples встраивает публичные proto-контракты мок-сервисов,
// которые показываются в карточках сервисов портала.
package protoexamples

import "embed"

// FS содержит proto-контракты мок-сервисов по путям billing/*.proto и trading/*.proto.
//
//go:embed billing/*.proto trading/*.proto
var FS embed.FS
