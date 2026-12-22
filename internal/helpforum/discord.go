package helpforum

const discordChannels = "https://discord.com/channels/1563490410607677582/"
const DiscordVideos = discordChannels + "1584873543865466880"

// Verified against the media slug in each help-videos starter post.
var videoThreads = map[string]string{
	"01-install-switch-patcher":     "1584874532450213980",
	"02-update-firmware-atmosphere": "1584874529006551040",
	"03-fix-unknown-package3":       "1584874524703330397",
	"04-fix-2123-0011":              "1584874520487919660",
	"05-link-account-2810-1224":     "1584874517791244451",
	"06-fix-boot-config-changed":    "1584874508039487600",
	"07-fix-2321-4992":              "1584874505304539198",
	"08-fix-nat-type-f":             "1584874498069631046",
	"09-fix-cloud-saves-prodkeys":   "1584874495100059698",
	"10-openpak-hoc":                "1584874491622723605",
	"11-uninstall-black-screen":     "1584874488619860019",
	"12-migrate-nextendo":           "1584874484458852478",
	"13-openpak-rewards":            "1584874479450853536",
	"14-report-bug-get-help":        "1584874476791668797",
	"15-updating-games-eshop":       "1584874473780416604",
}

// DiscordVideo returns the multilingual thread or the searchable forum.
func DiscordVideo(slug string) string {
	if id := videoThreads[slug]; id != "" {
		return discordChannels + id
	}
	return DiscordVideos
}
