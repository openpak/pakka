package discord

import (
	"context"
	"errors"
	"fmt"
	"os"
	"pakka/internal/helpforum"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	d "github.com/bwmarrin/discordgo"
)

var guides = map[string]string{
	"help":  communityHelp,
	"ayuda": "Busca el tema o código de error en **🎬・help-videos** y elige tu idioma: " + helpforum.DiscordVideos + "\nPara recibir ayuda en privado, visita <https://openpak.org/help>.",
	"ajuda": "Procure o tema ou código de erro em **🎬・help-videos** e escolha o seu idioma: " + helpforum.DiscordVideos + "\nPara obter ajuda em privado, aceda a <https://openpak.org/help>.",
}

// Recognize only our own exact previous text when rotating a saved guide.
var previousGuides = map[string]string{
	"help": `**Need help with OpenPak?**
Open the **OpenPak Community** app. Under **Troubleshooting**, choose **Video guides** or **Help forum**. For a private ticket, go to **Help → New request**.

Download the app: <https://openpak.org/downloads>`,
	"ayuda": `**¿Necesitas ayuda con OpenPak?**
Abre la aplicación **OpenPak Community**. En **Solución de problemas**, elige **Videoguías** o **Foro de ayuda**. Para enviar una consulta privada, ve a **Ayuda → Nueva solicitud**.

Descarga la aplicación: <https://openpak.org/downloads>`,
	"ajuda": `**Precisa de ajuda com o OpenPak?**
Abra a aplicação **OpenPak Community**. Em **Resolução de problemas**, escolha **Guias em vídeo** ou **Fórum de ajuda**. Para pedir ajuda em privado, aceda a **Ajuda → Novo pedido**.

Descarregue a aplicação: <https://openpak.org/downloads>`,
}

type guideAPI interface {
	ChannelMessages(string, int, string, string, string, ...d.RequestOption) ([]*d.Message, error)
	ChannelMessagesPinned(string, ...d.RequestOption) ([]*d.Message, error)
	ChannelMessageSendComplex(string, *d.MessageSend, ...d.RequestOption) (*d.Message, error)
	ChannelMessageDelete(string, string, ...d.RequestOption) error
	ChannelMessageUnpin(string, string, ...d.RequestOption) error
}

type stickyGuide struct {
	channel, owner, text, file string
}

func (g stickyGuide) owns(m *d.Message) bool {
	if m.Author == nil || m.Author.ID != g.owner {
		return false
	}
	if m.Content == g.text {
		return true
	}
	for name, current := range guides {
		if g.text == current && m.Content == previousGuides[name] {
			return true
		}
	}
	return false
}

// Save before unpinning. Recovery can always resume from this message ID.
func (g stickyGuide) save(id string) error {
	if err := os.WriteFile(g.file+".new", []byte(id), 0600); err != nil {
		return err
	}
	return os.Rename(g.file+".new", g.file)
}

func (g stickyGuide) check(ctx context.Context, api guideAPI, now time.Time) (string, error) {
	opt := d.WithContext(ctx)
	raw, err := os.ReadFile(g.file)
	if errors.Is(err, os.ErrNotExist) {
		pins, e := api.ChannelMessagesPinned(g.channel, opt)
		if e != nil {
			return "", e
		}
		for _, m := range pins {
			if g.owns(m) {
				if e = g.save(m.ID); e != nil {
					return "", e
				}
				raw = []byte(m.ID)
				break
			}
		}
		if len(raw) == 0 {
			return "", errors.New("no matching pinned guide")
		}
	} else if err != nil {
		return "", err
	}
	id := string(raw)
	if _, err = strconv.ParseUint(id, 10, 64); err != nil {
		return "", err
	}
	var old, latest *d.Message
	var last time.Time
	count := 0
	before := ""
	// Discord returns newest first. A newer copy means a previous send
	// succeeded but cleanup or the checkpoint was interrupted.
scan:
	for {
		page, e := api.ChannelMessages(g.channel, 100, before, "", "", opt)
		if e != nil {
			return "", e
		}
		for _, m := range page {
			if len(m.ID) < len(id) || len(m.ID) == len(id) && m.ID < id {
				break scan
			}
			if m.ID == id {
				if !g.owns(m) {
					return "", errors.New("guide changed")
				}
				old = m
				break scan
			}
			if g.owns(m) {
				latest = m
				continue
			}
			if m.Author != nil && !m.Author.Bot && (m.Type == d.MessageTypeDefault || m.Type == d.MessageTypeReply) {
				count++
				if m.Timestamp.After(last) {
					last = m.Timestamp
				}
			}
		}
		if len(page) < 100 {
			break
		}
		before = page[len(page)-1].ID
	}
	if old == nil && latest == nil {
		return "", errors.New("guide missing")
	}
	if old != nil && old.Pinned {
		if err = api.ChannelMessageUnpin(g.channel, id, opt); err != nil {
			return "", err
		}
		return "adopted", nil
	}
	action := "recovered"
	if latest == nil {
		if count < 10 {
			return "idle", nil
		}
		if now.Sub(last) < time.Minute || now.Sub(old.Timestamp) < 15*time.Minute {
			return "", nil
		}
		latest, err = api.ChannelMessageSendComplex(g.channel, &d.MessageSend{
			Content: g.text, Flags: d.MessageFlagsSuppressEmbeds | d.MessageFlagsSuppressNotifications,
			AllowedMentions: &d.MessageAllowedMentions{},
		}, opt)
		if err != nil {
			return "", err
		}
		action = "moved"
	}
	if old != nil {
		if err = api.ChannelMessageDelete(g.channel, id, opt); err != nil {
			return "", err
		}
	}
	return action, g.save(latest.ID)
}

// RunStickyGuides runs only on the gateway instance. Unknown channels and
// missing checkpoints without a matching seed pin never trigger a new post.
func (b *Bot) RunStickyGuides(ctx context.Context, channels []string, dir string) {
	if len(channels) == 0 {
		return
	}
	if dir == "" {
		b.log.Error("Discord sticky guides require state directory")
		return
	}
	idle := make(map[string]string)
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		for _, id := range channels {
			if ctx.Err() != nil {
				return
			}
			if _, err := strconv.ParseUint(id, 10, 64); err != nil {
				continue
			}
			ch, err := b.session.Channel(id, d.WithContext(ctx))
			if err != nil {
				b.log.Warn("Discord sticky channel unavailable")
				continue
			}
			text, ok := guides[strings.ToLower(ch.Name)]
			if !ok || ch.Type != d.ChannelTypeGuildText || len(b.guilds) > 0 && !b.guilds[ch.GuildID] {
				continue
			}
			// Do not re-read idle channel histories until another message arrives.
			if ch.LastMessageID != "" && idle[id] == ch.LastMessageID {
				continue
			}
			delete(idle, id)
			g := stickyGuide{id, b.ownID, text, filepath.Join(dir, "sticky-"+id)}
			action, err := g.check(ctx, b.session, time.Now())
			if err != nil {
				b.log.Warn("Discord sticky guide check failed", "channel", ch.Name, "error_type", fmt.Sprintf("%T", err))
			} else if action == "idle" {
				idle[id] = ch.LastMessageID
			} else if action != "" {
				b.log.Info("Discord sticky guide", "channel", ch.Name, "action", action)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
