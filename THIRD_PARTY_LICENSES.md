# Third-Party Licenses

Easy Tailcat incorporates open-source Go packages listed in [`go.mod`](go.mod) and Android libraries listed in [`android/app/build.gradle.kts`](android/app/build.gradle.kts). Below are the direct dependencies and their respective licenses and copyright holders:

## Go Dependencies

| Package | Version | License | Copyright / Attribution |
| :--- | :--- | :--- | :--- |
| `github.com/tailscale/tailcat` | `v0.8.0` | BSD-3-Clause | Tailscale Inc & contributors |
| `tailscale.com` | `v1.105.0-pre.0.20261118173401-6a92f86aceb2` | BSD-3-Clause | Tailscale Inc & contributors |
| `github.com/coder/websocket` | `v1.8.15` | ISC | Coder Technologies Inc & contributors |
| `github.com/psanford/wormhole-william` | `v1.0.8` | MIT | Peter Sanford |
| `salsa.debian.org/vasudev/gospake2` | `v0.0.0-20210510093858-d91629950ad1` | MIT | Vasudev Kamath |
| `fyne.io/systray` | `v1.12.2` | Apache-2.0 | Fyne / systray contributors |
| `github.com/jchv/go-webview2` | `v0.0.0-20260205173254-56598839c808` | MIT | John Chadwick & Serge Zaitsev |
| `github.com/spf13/cobra` | `v1.10.2` | Apache-2.0 | The Cobra Authors |
| `gvisor.dev/gvisor` | `v0.0.0-20261117040555-0303b2605d5e` | Apache-2.0 | The gVisor Authors |
| `github.com/mdp/qrterminal/v3` | `v3.2.0` | MIT | Mark Percival |
| `rsc.io/qr` | `v0.2.0` | BSD-3-Clause | The Go Authors |
| `golang.org/x/crypto` | `v0.60.0` | BSD-3-Clause | The Go Authors |
| `golang.org/x/sys` | `v0.50.0` | BSD-3-Clause | The Go Authors |

## Android Dependencies

| Library | Version | License | Copyright / Attribution |
| :--- | :--- | :--- | :--- |
| `androidx.core:core-ktx` | `1.13.1` | Apache-2.0 | The Android Open Source Project |
| `androidx.appcompat:appcompat` | `1.7.0` | Apache-2.0 | The Android Open Source Project |
| `androidx.activity:activity-ktx` | `1.9.2` | Apache-2.0 | The Android Open Source Project |
| `org.jetbrains.kotlin:kotlin-stdlib` | `1.9.24` | Apache-2.0 | JetBrains s.r.o. & Kotlin contributors |

Full license texts for all direct and transitive dependencies are available in the respective upstream repositories and in the Go/Gradle module caches when building from source.
