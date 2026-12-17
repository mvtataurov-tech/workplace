package ui

import (
	"fmt"
	"strings"
	"time"
)

// StreamState — стадия запроса к LLM, показываемая в индикаторе.
type StreamState int

const (
	StreamIdle       StreamState = iota // запроса не было
	StreamWaiting                       // отправлен, первого токена ещё нет
	StreamGenerating                    // токены поступают
	StreamDone                          // ответ получен целиком
	StreamCancelled                     // отменён пользователем
	StreamFailed                        // прерван ошибкой
)

// minSpeedWindow — минимальное время генерации, при котором скорость
// считается осмысленной (иначе первый же токен даёт «тысячи ток/сек»).
const minSpeedWindow = 250 * time.Millisecond

// spinnerFrames — кадры индикатора ожидания.
var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// StreamProgress — состояние и расчёты прогресса стриминга: число токенов,
// скорость, оценка времени до завершения. Не зависит от bubbletea и
// времени (текущий момент передаётся параметром), поэтому тестируется
// напрямую.
type StreamProgress struct {
	State  StreamState
	Tokens int  // получено токенов
	Exact  bool // число токенов точное (прислано сервером), иначе — оценка по чанкам
	Max    int  // ожидаемый максимум токенов (0 — неизвестен)

	// ReasoningRunes — сколько символов рассуждений модель уже прислала
	// (пока идут рассуждения, токенов ответа ещё нет).
	ReasoningRunes int

	Started    time.Time // момент отправки запроса
	FirstToken time.Time // момент первого токена
	Finished   time.Time // момент завершения / отмены / ошибки
}

// Active — идёт ли запрос (ожидание или генерация).
func (p StreamProgress) Active() bool {
	return p.State == StreamWaiting || p.State == StreamGenerating
}

// end возвращает момент, до которого считать время: «сейчас» для
// активного запроса, момент завершения для остальных.
func (p StreamProgress) end(now time.Time) time.Time {
	if p.Active() || p.Finished.IsZero() {
		return now
	}
	return p.Finished
}

// Elapsed — время с отправки запроса.
func (p StreamProgress) Elapsed(now time.Time) time.Duration {
	if p.Started.IsZero() {
		return 0
	}
	if d := p.end(now).Sub(p.Started); d > 0 {
		return d
	}
	return 0
}

// Speed — скорость генерации, токенов/сек (считается от первого токена,
// без времени ожидания). 0, если данных пока мало.
func (p StreamProgress) Speed(now time.Time) float64 {
	if p.FirstToken.IsZero() || p.Tokens == 0 {
		return 0
	}
	d := p.end(now).Sub(p.FirstToken)
	if d < minSpeedWindow {
		return 0
	}
	return float64(p.Tokens) / d.Seconds()
}

// Fraction — доля выполнения 0..1; ok=false, если максимум неизвестен.
func (p StreamProgress) Fraction() (float64, bool) {
	if p.Max <= 0 {
		return 0, false
	}
	f := float64(p.Tokens) / float64(p.Max)
	if f > 1 {
		f = 1
	}
	return f, true
}

// ETA — оценка времени до завершения; ok=false, если максимум или
// скорость неизвестны. Это верхняя оценка: ответ может закончиться раньше.
func (p StreamProgress) ETA(now time.Time) (time.Duration, bool) {
	speed := p.Speed(now)
	if p.Max <= 0 || speed <= 0 {
		return 0, false
	}
	left := p.Max - p.Tokens
	if left < 0 {
		left = 0
	}
	return time.Duration(float64(left) / speed * float64(time.Second)), true
}

// formatSeconds форматирует длительность: «6.5 сек» до 10 секунд,
// «18 сек» после.
func formatSeconds(d time.Duration) string {
	if d < 10*time.Second {
		return fmt.Sprintf("%.1f сек", d.Seconds())
	}
	return fmt.Sprintf("%d сек", int(d.Round(time.Second)/time.Second))
}

// StatusLine — строка статуса:
//
//	Думаю… (3.2 сек)
//	Генерирую… (150 токенов, 25 ток/сек)
//	Завершено (450 токенов за 18 сек)
func (p StreamProgress) StatusLine(now time.Time) string {
	switch p.State {
	case StreamWaiting:
		frame := spinnerFrames[int(p.Elapsed(now)/(100*time.Millisecond))%len(spinnerFrames)]
		if p.ReasoningRunes > 0 {
			return fmt.Sprintf("%s Рассуждаю… (%d симв., %s)", frame, p.ReasoningRunes, formatSeconds(p.Elapsed(now)))
		}
		return fmt.Sprintf("%s Думаю… (%s)", frame, formatSeconds(p.Elapsed(now)))

	case StreamGenerating:
		if speed := p.Speed(now); speed > 0 {
			return fmt.Sprintf("Генерирую… (%d токенов, %.0f ток/сек)", p.Tokens, speed)
		}
		return fmt.Sprintf("Генерирую… (%d токенов)", p.Tokens)

	case StreamDone:
		return fmt.Sprintf("Завершено (%d токенов за %s)", p.Tokens, formatSeconds(p.Elapsed(now)))

	case StreamCancelled:
		return fmt.Sprintf("Отменено (%d токенов за %s) — повторить: /retry", p.Tokens, formatSeconds(p.Elapsed(now)))

	case StreamFailed:
		return fmt.Sprintf("Стриминг прерван (%d токенов за %s) — повторить: /retry", p.Tokens, formatSeconds(p.Elapsed(now)))
	}
	return ""
}

// Bar-символы прогресс-бара.
const (
	barFilled = "█"
	barEmpty  = "░"
)

// RenderBar рисует полосу шириной width: доля frac заполнена.
func RenderBar(frac float64, width int) string {
	if width < 1 {
		width = 1
	}
	if frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	filled := int(frac*float64(width) + 0.5)
	return strings.Repeat(barFilled, filled) + strings.Repeat(barEmpty, width-filled)
}

// renderMarquee рисует «бегущую» полосу для неизвестного максимума:
// блок из трёх ячеек ходит туда-обратно по ширине width.
func renderMarquee(width int, elapsed time.Duration) string {
	if width < 4 {
		return strings.Repeat(barEmpty, width)
	}
	const block = 3
	span := width - block
	pos := int(elapsed/(80*time.Millisecond)) % (2 * span)
	if pos > span {
		pos = 2*span - pos
	}
	return strings.Repeat(barEmpty, pos) + strings.Repeat(barFilled, block) + strings.Repeat(barEmpty, span-pos)
}

// BarLine — строка прогресс-бара во время генерации:
//
//	[Стриминг] ████████░░░░░░░░░░░░ 450/1000 токенов (25 ток/сек) · ещё ~22 сек
//
// Если максимум неизвестен, вместо заполнения — бегущая полоса и только
// счётчик. Пустая строка, когда генерации нет.
func (p StreamProgress) BarLine(now time.Time, barWidth int) string {
	if p.State != StreamGenerating {
		return ""
	}

	var b strings.Builder
	b.WriteString("[Стриминг] ")

	if frac, ok := p.Fraction(); ok {
		b.WriteString(RenderBar(frac, barWidth))
		fmt.Fprintf(&b, " %d/%d токенов", p.Tokens, p.Max)
	} else {
		b.WriteString(renderMarquee(barWidth, p.Elapsed(now)))
		fmt.Fprintf(&b, " %d токенов", p.Tokens)
	}

	if speed := p.Speed(now); speed > 0 {
		fmt.Fprintf(&b, " (%.0f ток/сек)", speed)
	}
	if eta, ok := p.ETA(now); ok && eta > 0 {
		fmt.Fprintf(&b, " · ещё ~%s", formatSeconds(eta))
	}
	return b.String()
}
