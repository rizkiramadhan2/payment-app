package providers

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

type qrisField struct {
	ID    string
	Value string
}

func convertStaticQRISToDynamic(staticQRIS string, amount int64) (string, error) {
	if amount <= 0 {
		return "", errors.New("amount must be greater than zero")
	}

	staticQRIS = strings.TrimSpace(staticQRIS)
	fields, err := parseQRISFields(staticQRIS)
	if err != nil {
		return "", err
	}
	if err := validateQRISCRC(staticQRIS, fields); err != nil {
		return "", err
	}

	amountValue := strconv.FormatInt(amount, 10)
	if len(amountValue) > 99 {
		return "", errors.New("amount is too large for QRIS")
	}

	result := make([]qrisField, 0, len(fields)+2)
	hasPointOfInitiation := false
	insertedAmount := false
	for _, field := range fields {
		switch field.ID {
		case "01":
			field.Value = "12"
			hasPointOfInitiation = true
		case "54":
			field.Value = amountValue
			insertedAmount = true
		case "63":
			continue
		}

		if !insertedAmount && field.ID > "54" {
			result = append(result, qrisField{ID: "54", Value: amountValue})
			insertedAmount = true
		}
		result = append(result, field)
	}
	if !hasPointOfInitiation {
		insertion := 1
		if len(result) == 0 || result[0].ID != "00" {
			insertion = 0
		}
		result = append(result, qrisField{})
		copy(result[insertion+1:], result[insertion:])
		result[insertion] = qrisField{ID: "01", Value: "12"}
	}
	if !insertedAmount {
		result = append(result, qrisField{ID: "54", Value: amountValue})
	}

	var builder strings.Builder
	for _, field := range result {
		if len(field.Value) > 99 {
			return "", fmt.Errorf("QRIS field %s exceeds 99 bytes", field.ID)
		}
		builder.WriteString(field.ID)
		builder.WriteString(fmt.Sprintf("%02d", len(field.Value)))
		builder.WriteString(field.Value)
	}
	builder.WriteString("6304")
	crc := qrisCRC16([]byte(builder.String()))
	builder.WriteString(fmt.Sprintf("%04X", crc))
	return builder.String(), nil
}

func parseQRISFields(value string) ([]qrisField, error) {
	if value == "" {
		return nil, errors.New("static QRIS is empty")
	}

	fields := make([]qrisField, 0, 16)
	for offset := 0; offset < len(value); {
		if len(value)-offset < 4 {
			return nil, fmt.Errorf("invalid QRIS field header at byte %d", offset)
		}
		id := value[offset : offset+2]
		lengthValue := value[offset+2 : offset+4]
		length, err := strconv.Atoi(lengthValue)
		if err != nil {
			return nil, fmt.Errorf("invalid QRIS field length %q at byte %d", lengthValue, offset+2)
		}
		valueStart := offset + 4
		valueEnd := valueStart + length
		if valueEnd > len(value) {
			return nil, fmt.Errorf("QRIS field %s exceeds payload length", id)
		}
		fields = append(fields, qrisField{ID: id, Value: value[valueStart:valueEnd]})
		offset = valueEnd
	}
	if len(fields) == 0 || fields[0].ID != "00" {
		return nil, errors.New("invalid QRIS payload format")
	}
	return fields, nil
}

func validateQRISCRC(value string, fields []qrisField) error {
	if len(fields) == 0 || fields[len(fields)-1].ID != "63" || len(fields[len(fields)-1].Value) != 4 {
		return errors.New("QRIS payload is missing CRC field")
	}
	if len(value) < 4 {
		return errors.New("invalid QRIS CRC field")
	}
	providedCRC := strings.ToUpper(fields[len(fields)-1].Value)
	expectedCRC := fmt.Sprintf("%04X", qrisCRC16([]byte(value[:len(value)-4])))
	if providedCRC != expectedCRC {
		return fmt.Errorf("invalid QRIS CRC: got %s, want %s", providedCRC, expectedCRC)
	}
	return nil
}

func qrisCRC16(value []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, item := range value {
		crc ^= uint16(item) << 8
		for bit := 0; bit < 8; bit++ {
			if crc&0x8000 != 0 {
				crc = (crc << 1) ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}
