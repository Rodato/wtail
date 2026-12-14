# wtail

WhatsApp en la terminal, con pinta de log. Nada en pantalla dice «WhatsApp»: la ventana se llama `tail -f /var/log/worker/app.log`, todo es monocromo y con `Ctrl+B` la pantalla entera pasa a un log falso que sigue corriendo.

Inspirado en [este post](https://x.com/thevicpec/status/2132426019525312806). Hecho en Go con [whatsmeow](https://github.com/tulir/whatsmeow) (el protocolo de WhatsApp Web, vinculado como un dispositivo más) y [tview](https://github.com/rivo/tview).

## Uso

```sh
wtail            # la primera vez muestra un QR: Ajustes → Dispositivos vinculados → Vincular un dispositivo
wtail --phone 573001234567   # vincular con código en vez de QR
wtail --demo     # chats inventados, sin conectar nada
wtail --anon     # arranca con los nombres como ids hex
wtail --no-read  # nunca manda doble check azul
wtail --logout   # desvincula y borra la sesión local
```

| Tecla | Qué hace |
|---|---|
| `Tab` / `Shift+Tab` | Chats → Groups → log → línea de escritura |
| `Enter` | abre el chat seleccionado / manda la línea |
| `Esc` | vuelve a la lista |
| `PgUp` / `PgDn` | sube y baja el historial mientras escribes |
| `Ctrl+B` o `F12` | log falso a pantalla completa (y de vuelta) |
| `Ctrl+N` | nombres anónimos (hash hex) |
| `Ctrl+C` | salir |

Comandos en la línea: `/open +573001234567` (chat nuevo con un número), `/find texto` (filtra las dos listas; `/find` solo lo limpia), `/anon`, `/help`, `/quit`. `//texto` manda una línea que empieza con `/`.

## Qué guarda y dónde

Todo vive en `~/.local/share/wtail/` (carpeta `0700`):

- `session.db`: las llaves del dispositivo vinculado. **Quien tenga este archivo tiene tu WhatsApp**: no lo copies ni lo subas.
- `wtail.db`: chats y mensajes en texto plano (lo que llega en vivo y el historial reciente que WhatsApp manda al vincular).
- `wtail.log`: log técnico de la conexión.

## Límites

- Es un cliente no oficial: va contra los términos de WhatsApp. Para uso personal normal el riesgo es bajo, pero existe; no lo uses para mandar en masa.
- Fotos, audios y documentos se ven como `[image]`, `[voice 0:12]`, `[file x.pdf]`; todavía no se descargan.
- El disfraz es solo de pantalla: la red de la oficina igual ve tráfico a los servidores de WhatsApp.

## Desarrollo

```sh
go build -o wtail .
go test -race ./...    # dibuja la UI en una pantalla simulada (demo, anon, log falso, envío)
```
