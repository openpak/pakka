module pakka

go 1.26.0

require (
	github.com/bwmarrin/discordgo v0.29.0
	github.com/jackc/pgx/v5 v5.11.0
)

// Keep WebSocket, x/crypto and x/sys above DiscordGo's older transitive
// requirements. Verify the selected versions before changing these pins.
require (
	github.com/gorilla/websocket v1.5.3 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.2 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)
