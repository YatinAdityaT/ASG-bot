package scheduler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"

	"whatsappBot/meetmonitor"
	"whatsappBot/utils"
)

type imageUploader interface {
	Upload(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error)
}

type streakImageTask struct {
	database *sql.DB
	group    string
	key      string
	caption  string
	title    string
	members  []engagementMember
	mentions []string
	dueAt    time.Time
}

func (p *EngagementProvider) streakImageTask(
	ctx context.Context,
	roster meetmonitor.CallRoster,
	now time.Time,
) (ScheduledTask, error) {
	if p.imageGroup == "" {
		return nil, nil
	}
	if _, err := types.ParseJID(p.imageGroup); err != nil {
		return nil, fmt.Errorf("invalid streak image group: %w", err)
	}

	localNow := now.In(engagementLocation)
	if !isEngagementInvitationDay(localNow) {
		return nil, nil
	}
	slot, scheduled := currentEngagementSlot(localNow)
	if slot == nil {
		return nil, nil
	}
	key := fmt.Sprintf(
		"engagement-streak-image-%s-%04d",
		localNow.Format("2006-01-02"),
		slot.minutes,
	)
	delivered, err := engagementDeliveryExists(ctx, p.database, key)
	if err != nil || delivered {
		return nil, err
	}

	members, err := p.activeMembers(ctx, now, map[string]struct{}{})
	if err != nil {
		return nil, err
	}
	if len(members) == 0 {
		return nil, nil
	}
	excluded := p.currentUsernames(ctx, roster)
	if err := p.addDNDUsernames(ctx, now, excluded); err != nil {
		return nil, err
	}
	invitees, err := p.activeMembers(ctx, now, excluded)
	if err != nil {
		return nil, err
	}
	caption := "📅 MON/WED/FRI STREAK CHECK-IN"
	if mentions := memberMentionList(invitees, false); mentions != "" {
		caption += "\n" + mentions +
			" — join the call and keep your momentum going!"
	} else {
		caption += "\nKeep showing up and keep the streak going!"
	}
	return &streakImageTask{
		database: p.database,
		group:    p.imageGroup,
		key:      key,
		caption:  caption,
		title:    "MON WED FRI STREAKS",
		members:  members,
		mentions: memberJIDs(invitees),
		dueAt:    scheduled.UTC(),
	}, nil
}

func (task *streakImageTask) Run(
	ctx context.Context,
	sender utils.MessageSender,
) error {
	uploader, ok := sender.(imageUploader)
	if !ok {
		return errorsNewImageUploadUnsupported()
	}
	imageBytes, err := renderStreakImage(task.title, task.members)
	if err != nil {
		return fmt.Errorf("render streak image: %w", err)
	}
	upload, err := uploader.Upload(ctx, imageBytes, whatsmeow.MediaImage)
	if err != nil {
		return fmt.Errorf("upload streak image: %w", err)
	}
	group, err := types.ParseJID(task.group)
	if err != nil {
		return err
	}
	messageID := deterministicStreakImageID(task.key)
	width, height := uint32(1200), uint32(675)
	message := &waProto.Message{ImageMessage: &waProto.ImageMessage{
		URL:           proto.String(upload.URL),
		DirectPath:    proto.String(upload.DirectPath),
		MediaKey:      upload.MediaKey,
		FileEncSHA256: upload.FileEncSHA256,
		FileSHA256:    upload.FileSHA256,
		FileLength:    proto.Uint64(upload.FileLength),
		Mimetype:      proto.String("image/png"),
		Caption:       proto.String(task.caption),
		Width:         &width,
		Height:        &height,
		ContextInfo: &waProto.ContextInfo{
			MentionedJID: task.mentions,
		},
	}}
	if _, err = sender.SendMessage(
		ctx,
		group,
		message,
		whatsmeow.SendRequestExtra{ID: messageID},
	); err != nil {
		return fmt.Errorf("send streak image: %w", err)
	}
	if _, err = task.database.ExecContext(ctx, `
		INSERT INTO engagement_deliveries (
			idempotency_key, chat_id, message_id, delivered_at
		) VALUES (?, ?, ?, ?)
		ON CONFLICT (idempotency_key) DO NOTHING
	`, task.key, task.group, string(messageID), time.Now().UTC().UnixNano()); err != nil {
		return fmt.Errorf("record streak image delivery: %w", err)
	}
	return nil
}

func (task *streakImageTask) Time() time.Time {
	return task.dueAt
}

func (task *streakImageTask) ID() string {
	return task.key
}

func engagementDeliveryExists(
	ctx context.Context,
	database *sql.DB,
	key string,
) (bool, error) {
	var count int
	if err := database.QueryRowContext(
		ctx,
		"SELECT COUNT(*) FROM engagement_deliveries WHERE idempotency_key = ?",
		key,
	).Scan(&count); err != nil {
		return false, fmt.Errorf("check engagement delivery: %w", err)
	}
	return count != 0, nil
}

func deterministicStreakImageID(key string) types.MessageID {
	sum := sha256.Sum256([]byte("streak-image:" + key))
	return types.MessageID(strings.ToUpper(hex.EncodeToString(sum[:10])))
}

func errorsNewImageUploadUnsupported() error {
	return fmt.Errorf("message sender does not support image uploads")
}

func currentEngagementSlot(
	localNow time.Time,
) (*engagementSlot, time.Time) {
	for index := range engagementSlots {
		slot := &engagementSlots[index]
		slotTime := time.Date(
			localNow.Year(),
			localNow.Month(),
			localNow.Day(),
			slot.minutes/60,
			slot.minutes%60,
			0,
			0,
			engagementLocation,
		)
		if !localNow.Before(slotTime) &&
			localNow.Before(slotTime.Add(invitationCatchup)) {
			return slot, slotTime
		}
	}
	return nil, time.Time{}
}

func renderStreakImage(
	title string,
	members []engagementMember,
) ([]byte, error) {
	canvas := image.NewRGBA(image.Rect(0, 0, 1200, 675))
	fill(canvas, color.RGBA{R: 10, G: 17, B: 34, A: 255})
	fillRect(canvas, 54, 48, 10, 90, color.RGBA{R: 76, G: 201, B: 240, A: 255})
	drawBitmapText(canvas, 86, 54, strings.ToUpper(title), 6,
		color.RGBA{R: 244, G: 247, B: 255, A: 255})
	drawBitmapText(canvas, 88, 112, "ACCOUNTABILITY CALL  LAST 5 DAYS", 3,
		color.RGBA{R: 143, G: 158, B: 188, A: 255})

	limit := len(members)
	if limit > 8 {
		limit = 8
	}
	for index := 0; index < limit; index++ {
		column := index % 2
		row := index / 2
		x := 54 + column*570
		y := 170 + row*112
		member := members[index]
		fillRect(canvas, x, y, 522, 92,
			color.RGBA{R: 21, G: 31, B: 56, A: 255})
		fillRect(canvas, x, y, 6, 92,
			streakAccent(member.streak))
		name := truncateASCII(strings.ToUpper(member.person.CanonicalName), 18)
		drawBitmapText(canvas, x+24, y+16, name, 4,
			color.RGBA{R: 239, G: 244, B: 255, A: 255})
		stats := fmt.Sprintf("%d DAY STREAK  %d OF 5 ACTIVE",
			member.streak, member.activeDays)
		drawBitmapText(canvas, x+24, y+57, stats, 2,
			color.RGBA{R: 164, G: 179, B: 209, A: 255})
		for day := 0; day < 5; day++ {
			dot := color.RGBA{R: 54, G: 66, B: 91, A: 255}
			if day < member.activeDays {
				dot = color.RGBA{R: 76, G: 201, B: 240, A: 255}
			}
			fillRect(canvas, x+390+day*22, y+60, 14, 14, dot)
		}
	}
	footer := "SHOW UP TODAY. KEEP THE CHAIN GOING."
	if len(members) > limit {
		footer = fmt.Sprintf("+%d MORE  %s", len(members)-limit, footer)
	}
	drawBitmapText(canvas, 54, 634, footer, 3,
		color.RGBA{R: 117, G: 228, B: 169, A: 255})

	var encoded bytes.Buffer
	if err := png.Encode(&encoded, canvas); err != nil {
		return nil, err
	}
	return encoded.Bytes(), nil
}

func streakAccent(streak int) color.RGBA {
	switch {
	case streak >= 5:
		return color.RGBA{R: 255, G: 103, B: 92, A: 255}
	case streak >= 3:
		return color.RGBA{R: 255, G: 181, B: 71, A: 255}
	default:
		return color.RGBA{R: 117, G: 228, B: 169, A: 255}
	}
}

func fill(destination draw.Image, value color.Color) {
	draw.Draw(destination, destination.Bounds(), &image.Uniform{C: value},
		image.Point{}, draw.Src)
}

func fillRect(
	destination draw.Image,
	x, y, width, height int,
	value color.Color,
) {
	draw.Draw(
		destination,
		image.Rect(x, y, x+width, y+height),
		&image.Uniform{C: value},
		image.Point{},
		draw.Src,
	)
}

func drawBitmapText(
	destination draw.Image,
	x, y int,
	text string,
	scale int,
	value color.Color,
) {
	cursor := x
	for _, character := range strings.ToUpper(text) {
		glyph, exists := streakGlyphs[character]
		if !exists {
			glyph = streakGlyphs['?']
		}
		for row, bits := range glyph {
			for column, pixel := range bits {
				if pixel == '1' {
					fillRect(
						destination,
						cursor+column*scale,
						y+row*scale,
						scale,
						scale,
						value,
					)
				}
			}
		}
		cursor += 6 * scale
	}
}

func truncateASCII(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	if limit < 2 {
		return string(runes[:limit])
	}
	return string(runes[:limit-1]) + "."
}

var streakGlyphs = map[rune][]string{
	' ': {"00000", "00000", "00000", "00000", "00000", "00000", "00000"},
	'A': {"01110", "10001", "10001", "11111", "10001", "10001", "10001"},
	'B': {"11110", "10001", "10001", "11110", "10001", "10001", "11110"},
	'C': {"01111", "10000", "10000", "10000", "10000", "10000", "01111"},
	'D': {"11110", "10001", "10001", "10001", "10001", "10001", "11110"},
	'E': {"11111", "10000", "10000", "11110", "10000", "10000", "11111"},
	'F': {"11111", "10000", "10000", "11110", "10000", "10000", "10000"},
	'G': {"01111", "10000", "10000", "10111", "10001", "10001", "01111"},
	'H': {"10001", "10001", "10001", "11111", "10001", "10001", "10001"},
	'I': {"11111", "00100", "00100", "00100", "00100", "00100", "11111"},
	'J': {"00111", "00010", "00010", "00010", "10010", "10010", "01100"},
	'K': {"10001", "10010", "10100", "11000", "10100", "10010", "10001"},
	'L': {"10000", "10000", "10000", "10000", "10000", "10000", "11111"},
	'M': {"10001", "11011", "10101", "10101", "10001", "10001", "10001"},
	'N': {"10001", "11001", "10101", "10011", "10001", "10001", "10001"},
	'O': {"01110", "10001", "10001", "10001", "10001", "10001", "01110"},
	'P': {"11110", "10001", "10001", "11110", "10000", "10000", "10000"},
	'Q': {"01110", "10001", "10001", "10001", "10101", "10010", "01101"},
	'R': {"11110", "10001", "10001", "11110", "10100", "10010", "10001"},
	'S': {"01111", "10000", "10000", "01110", "00001", "00001", "11110"},
	'T': {"11111", "00100", "00100", "00100", "00100", "00100", "00100"},
	'U': {"10001", "10001", "10001", "10001", "10001", "10001", "01110"},
	'V': {"10001", "10001", "10001", "10001", "10001", "01010", "00100"},
	'W': {"10001", "10001", "10001", "10101", "10101", "10101", "01010"},
	'X': {"10001", "10001", "01010", "00100", "01010", "10001", "10001"},
	'Y': {"10001", "10001", "01010", "00100", "00100", "00100", "00100"},
	'Z': {"11111", "00001", "00010", "00100", "01000", "10000", "11111"},
	'0': {"01110", "10001", "10011", "10101", "11001", "10001", "01110"},
	'1': {"00100", "01100", "00100", "00100", "00100", "00100", "01110"},
	'2': {"01110", "10001", "00001", "00010", "00100", "01000", "11111"},
	'3': {"11110", "00001", "00001", "01110", "00001", "00001", "11110"},
	'4': {"00010", "00110", "01010", "10010", "11111", "00010", "00010"},
	'5': {"11111", "10000", "10000", "11110", "00001", "00001", "11110"},
	'6': {"01110", "10000", "10000", "11110", "10001", "10001", "01110"},
	'7': {"11111", "00001", "00010", "00100", "01000", "01000", "01000"},
	'8': {"01110", "10001", "10001", "01110", "10001", "10001", "01110"},
	'9': {"01110", "10001", "10001", "01111", "00001", "00001", "01110"},
	'/': {"00001", "00010", "00010", "00100", "01000", "01000", "10000"},
	'-': {"00000", "00000", "00000", "11111", "00000", "00000", "00000"},
	'.': {"00000", "00000", "00000", "00000", "00000", "01100", "01100"},
	'?': {"01110", "10001", "00001", "00010", "00100", "00000", "00100"},
}
