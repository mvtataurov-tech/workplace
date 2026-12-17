---
id: arch_001
type: architecture
status: approved
title: Архитектура auth
---
# Архитектура

Модуль `auth` (main.go, utils.go) выдаёт JWT; хранилище сессий отделено от HTTP-слоя.
