---
title: Demo em vídeo da Payments Platform em Go
status: recorded-locally
updated: 2026-11-30
related: [observability.md, deployment.md]
---

# Demo: Payments Platform em Go

[`payments-platform-go-demo.mp4`](payments-platform-go-demo.mp4): 2 min 04 s, 1920×1080, H.264 + AAC.

## O que aparece

| Trecho | Origem |
| --- | --- |
| Abertura, stack local, métricas, k6, gate, encerramento | Cartões animados (HTML renderizado). Os números de k6 e do gate vêm de uma execução anterior do `ci-local`, não desta gravação. |
| Terminal | `docker ps` da stack Compose `golang-payments` e `newman run` da collection Postman contra `http://127.0.0.1:18080`: 54 requests, 65 asserções, 0 falhas. A saída é real, reexibida linha a linha. |
| Jaeger | Busca e trace real de `POST /api/v1/payments` com resposta 201. A API emite hoje um span HTTP por request; não há spans filhos de banco ou fila. |
| Grafana | Dashboard provisionado `Payments Platform`, com tráfego Newman em ritmo abaixo do rate limit de autenticação. O pico de 401/429 no início da janela veio de uma rodada de tráfego mais rápida, feita antes da gravação, que excedeu esse limite. |
| Prometheus | Consulta de taxa HTTP por status, outbox pendente e filas de notificação. |
| RabbitMQ | Painel de gestão do broker da stack: filas, DLQ e exchange `payments.events`. |

## Como foi produzido

1. Stack local com `deploy/compose.yaml` + `deploy/compose.observability.yaml`.
2. Tráfego: `newman run postman/payments-platform.local.postman_collection.json --env-var baseUrl=http://127.0.0.1:18080`, uma iteração a cada ~15 s.
3. Telas gravadas com Playwright (Chromium) em 1920×1080. O painel do RabbitMQ foi exposto com um encaminhamento de porta temporário, removido depois.
4. Montagem com FFmpeg: transições `xfade`, legendas `drawtext` e trilha instrumental sintetizada localmente (`aevalsrc`), normalizada com `loudnorm`. Nenhum asset externo.

Não houve ambiente de nuvem, provedor de pagamento real nem dados pessoais. Os usuários são sintéticos e são apagados pela própria collection.

## Eval

- Newman na gravação: 54 requests, 65 asserções, 0 falhas; 12 iterações seguidas no ritmo da gravação, todas com 0 falhas.
- Arquivo conferido com `ffprobe` (H.264 1920×1080 + AAC, 123,9 s) e por quadros-chave de cada cena.
- `gitleaks dir docs/demo`: nenhum achado.
- Não verificado nesta gravação: os números de k6 e gate dos cartões animados.
