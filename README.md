# openDot

openDot turns an Echo Dot (2nd Gen, model RS03QR) into a voice speaker for the model you choose. The wake word, microphone, and speaker stay on the Dot. The answer comes from your provider, OpenRouter by default. The Dot remembers the conversation. You change settings in a browser. There is no Alexa, no home server, and no companion app.

Once it is flashed, it behaves like an appliance. Plug it in, join it to Wi-Fi from a phone, paste in your token, and talk.

## Who it is for

openDot is for someone who wants a voice speaker and does not want to run Home Assistant, a controller, or any other machine at home. You need an OpenRouter account, or you need to be willing to get one. A person setting the Dot up for a household is the same user.

Everyone else in the house only talks to the finished device. They never flash it, open settings, or see a token.

## How it works

The Dot does not run a language model. It listens, keeps a notebook, sends your audio plus the relevant notes, and plays the spoken reply.

1. Flash it once, over USB, from a computer. After that, a computer is not required.
2. On first boot it has no Wi-Fi saved, so it opens its own network, `openDot-XXXX`. The ring shows that it is waiting. Join that network from a phone. The page is at `http://192.168.4.1` if it does not open on its own.
3. Pick the home Wi-Fi network and enter the password. The Dot joins that network and the setup network goes away.
4. Find the Dot in the router's device list. Its name is openDot. Open that address in a browser and finish setup: endpoint, model, and your token.
5. Say the wake word, ask something, and the Dot answers. The next time, it still knows what you said.

A wrong Wi-Fi password, or a network that disappears, sends the Dot back to setup mode on its own. There is no lockout and no cable.

Each time you stop speaking, two requests go out together. One carries the audio and asks for a spoken reply. The other writes down what you said, so the Dot can remember it as text. The reply starts as soon as the audio arrives. Remembering does not hold it up. A short cleanup pass tidies the transcript after playback has started. About every ten turns, the older conversation is folded into a short summary.

The reply is request and response. You cannot talk over an answer that is already playing, and there is a short pause before it starts.

Memory lives only on that Dot. It keeps recent turns, a few lasting facts (names, preferences, things you asked it to remember), and one rolling summary of anything older. Follow-ups work, including after a reboot. Captured audio is not kept. Export the memory before you reflash, because a reflash takes it with the device. You can also clear it from the settings page.

OpenRouter is the default, not a requirement baked into the device. The endpoint, the model, and the token are settings. The usual model is `openai/gpt-audio`. It has to accept audio and text together and return audio. A text-only model will not speak, and the settings page says so. Any compatible audio endpoint can be used instead.

Each turn uses your token for the spoken reply, a transcription, and a small text cleanup, plus a summary refresh about every ten turns. openDot adds no charge of its own.

Volume and mute stay on the Dot's buttons. The ring shows listening, thinking, speaking, and errors.

## What you need

- An Echo Dot (2nd Gen), model **RS03QR**. Buy that revision only. Keep an unflashed unit off Wi-Fi so it cannot update itself before you flash it.
- An OpenRouter account and an API token. openDot does not ship with one.
- A computer and a micro-USB cable, once, for the flash.
- A phone with a browser, for Wi-Fi setup. A computer browser is fine for the full settings page.
- A wall adapter and 2.4 GHz Wi-Fi after that.

The Dot runs emOS, a small Linux that replaces Fire OS. The program on it is one Go binary. Nothing else has to be installed, and nothing else has to stay running.

## In and out

**In.** Wake word, a spoken reply, memory on the Dot, and a settings page served by the Dot itself, including first-time Wi-Fi setup. You can change the endpoint, model, token, wake word, and Wi-Fi without flashing again.

**Out.** Alexa, an Amazon account, and any Alexa feature. Home Assistant, a controller, a Raspberry Pi, Docker, or any other server at home. A companion app. A model running on the Dot. Other Echo models. Interrupting a reply that is already playing. A cloud copy of your memory, and an account with us. Updates over the air: a later version means a reflash, or a manual procedure written down for that version.

If you want the Dot as a Home Assistant voice satellite, use [EchoMuse](https://github.com/wilbowes/EchoMuse) instead.

## Later: tools

This version talks and remembers. A later one, written up separately and not started until this one works end to end, would let the Dot do a fixed list of things when you ask. The model does not send the mail or place the call itself. It asks the program on the Dot to run one named tool. The Dot checks the request. Before it sends a message or dials, it reads the action back and waits for a yes.

The first set named for that version is email, contacts, calendar, a web lookup, notes and reminders, changing the Dot's own settings by voice, and calling. Calling means an internet call through a voice provider, such as “Call Mom,” after the contact is confirmed. The Dot cannot do a phone's carrier Wi-Fi calling. It has no SIM.

After that first set, the same pattern could cover texts, announcements between Dots, voicemail, lights and locks, timers and lists, weather, a short news brief, and music. Spending money waits until confirmation and limits exist. None of this needs new hardware, and none of it changes the version described above.

## License

openDot is [MIT](LICENSE). It is based on [EchoMuse](https://github.com/wilbowes/EchoMuse) by Wil Bowes, which is also MIT. EchoMuse's license notices, and the licenses of bundled third-party pieces, stay with this project.

openDot is not affiliated with Amazon, EchoMuse, OpenRouter, or Meta. The similar name is a coincidence. EchoMuse uses "Muse" in the ordinary sense and is not a Meta product.
