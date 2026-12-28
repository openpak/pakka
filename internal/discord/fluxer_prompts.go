// SPDX-License-Identifier: AGPL-3.0-only
package discord

import "strings"

type ticketPrompts struct {
	questions [5]string
	receipt   string
	help      string
}

const legacyFirst = "1/5 · Which console or platform? Reply with Switch, Wii U, 3DS, Wii, DS, PlayStation, Xbox, PC or another platform. Keep private details and keys out of this ticket."

const (
	setupLink       = " <https://docs.openpak.org/players/start-here/>\n"
	connectionLinks = " <https://status.openpak.org/> · <https://docs.openpak.org/players/troubleshooting/>\n"
)

func ticketHelp(text string) bool { return strings.EqualFold(strings.TrimSpace(text), "!help") }

var ticketLanguages = map[string]ticketPrompts{
	"en": {
		help: "Automated help · Keep passwords and sign-in codes private.\n" +
			"Setting up? Choose your platform." + setupLink +
			"Can't connect? Check for outages, then look up your error code." + connectionLinks +
			"Reporting a bug? Finish the five questions for staff review. If you already finished, add details here.",
		questions: [5]string{
			"Pakka will ask five automated questions. For Spanish send `!restart es`. For Portuguese send `!restart pt`.\n" + legacyFirst,
			"2/5 · Which game? Include the title and game version, or say “not game-specific”.",
			"3/5 · Are you playing on hardware or an emulator? For an emulator, include its name, build and operating system.",
			"4/5 · Which firmware and OpenPak patcher versions are installed? Say “unknown” if unsure.",
			"5/5 · What happened? Include steps to reproduce, what you expected and any error code. You can attach a redacted screenshot with your message.",
		},
		receipt: "Thanks. Your ticket is with staff. You can add details in this thread.",
	},
	"es": {
		help: "Ayuda automática · No compartas contraseñas ni códigos de acceso.\n" +
			"¿Necesitas configurar el juego? Elige tu plataforma." + setupLink +
			"¿No puedes conectarte? Comprueba el estado del servicio y busca tu código de error." + connectionLinks +
			"¿Encontraste un fallo? Responde las cinco preguntas para que el equipo lo revise. Si ya terminaste, añade detalles aquí.",
		questions: [5]string{
			"Pakka te hará cinco preguntas automáticas.\n1/5 · ¿Qué consola o plataforma usas? No compartas datos privados ni claves.",
			"2/5 · ¿Qué juego es? Indica el título y la versión. Si no se trata de un juego concreto, escribe «ninguno».",
			"3/5 · ¿Juegas en una consola o en un emulador? Si usas un emulador, indica su nombre, versión y sistema operativo.",
			"4/5 · ¿Qué versiones del sistema y del parche de OpenPak tienes instaladas? Si no lo sabes, escribe «no lo sé».",
			"5/5 · ¿Qué ocurrió? Cuéntanos cómo repetir el problema, qué esperabas y si apareció algún código de error. Si adjuntas una captura, oculta los datos privados.",
		},
		receipt: "Gracias. El equipo de soporte ha recibido tu informe. Puedes añadir detalles en este hilo.",
	},
	"pt": {
		help: "Ajuda automática · Não compartilhe senhas nem códigos de acesso.\n" +
			"Precisa de ajuda para configurar? Escolha sua plataforma." + setupLink +
			"Não consegue se conectar? Confira o estado do serviço e procure seu código de erro." + connectionLinks +
			"Encontrou um erro? Responda às cinco perguntas para que a equipe analise o caso. Se já terminou, acrescente detalhes aqui.",
		questions: [5]string{
			"Pakka vai fazer cinco perguntas automáticas.\n1/5 · Qual é o console ou a plataforma? Não compartilhe dados privados nem chaves.",
			"2/5 · Qual é o jogo? Informe o título e a versão. Se o problema não for de um jogo específico, escreva “nenhum”.",
			"3/5 · Você joga em um console ou em um emulador? Se usar um emulador, informe o nome, a versão e o sistema operacional.",
			"4/5 · Quais versões do sistema e do patch do OpenPak estão instaladas? Se não souber, escreva “não sei”.",
			"5/5 · O que aconteceu? Descreva como reproduzir o problema, o que esperava e qualquer código de erro. Se anexar uma captura de tela, oculte os dados privados.",
		},
		receipt: "Obrigado. A equipe de suporte recebeu seu relato. Você pode acrescentar detalhes nesta conversa.",
	},
}

// Old tickets have no language field. Their remaining questions are unchanged.
func promptsFor(language string) ticketPrompts {
	if prompts, ok := ticketLanguages[language]; ok {
		return prompts
	}
	return ticketLanguages["en"]
}

func ticketLanguage(text, command, fallback string) (string, bool) {
	fields := strings.Fields(strings.ToLower(text))
	if len(fields) == 1 && fields[0] == command {
		return fallback, true
	}
	if len(fields) == 2 && fields[0] == command {
		_, ok := ticketLanguages[fields[1]]
		return fields[1], ok
	}
	return "", false
}
