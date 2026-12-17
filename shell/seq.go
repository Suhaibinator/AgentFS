package shell

import (
	"context"
	"io"
	"math/big"
	"strings"
)

type seqOptions struct {
	separator  string
	equalWidth bool
}

func seqCommand(ctx context.Context, c *Call) error {
	options, operands, err := parseSeqOptions(c.Args)
	if err != nil {
		return err
	}
	firstText, stepText, lastText := "1", "1", ""
	switch len(operands) {
	case 1:
		lastText = operands[0]
	case 2:
		firstText, lastText = operands[0], operands[1]
	case 3:
		firstText, stepText, lastText = operands[0], operands[1], operands[2]
	default:
		return usageErrorf("expected LAST, FIRST LAST, or FIRST INCREMENT LAST")
	}

	// GNU seq skips leading ASCII whitespace before interpreting the
	// number, including its sign and the width used for zero padding.
	const spaces = " \t\n\v\f\r"
	firstText = strings.TrimLeft(firstText, spaces)
	stepText = strings.TrimLeft(stepText, spaces)
	lastText = strings.TrimLeft(lastText, spaces)
	var current, increment, last big.Int
	for _, operand := range []struct {
		text string
		dest *big.Int
	}{
		{firstText, &current}, {stepText, &increment}, {lastText, &last},
	} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, ok := operand.dest.SetString(operand.text, 10); !ok {
			return usageErrorf("invalid integer %q. Decimal operands are unsupported", operand.text)
		}
	}
	direction := increment.Sign()
	if direction == 0 {
		return usageErrorf("increment must not be zero")
	}
	if current.Cmp(&last) == direction {
		return nil
	}

	width := 0
	if options.equalWidth {
		width = max(len(strings.TrimPrefix(firstText, "+")), len(strings.TrimPrefix(lastText, "+")))
	}
	zeros := strings.Repeat("0", width)
	negativeZero := current.Sign() == 0 && firstText[0] == '-'
	var digits, chunk []byte
	first := true
	for current.Cmp(&last) != direction {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk = chunk[:0]
		if !first {
			chunk = append(chunk, options.separator...)
		}
		digits = current.Append(digits[:0], 10)
		if first && negativeZero {
			digits = append(digits[:0], '-', '0')
		}
		if padding := width - len(digits); padding > 0 {
			number := digits
			if number[0] == '-' {
				chunk = append(chunk, '-')
				number = number[1:]
			}
			chunk = append(chunk, zeros[:padding]...)
			chunk = append(chunk, number...)
		} else {
			chunk = append(chunk, digits...)
		}
		n, err := c.Stdout.Write(chunk)
		if err != nil {
			return err
		}
		if n != len(chunk) {
			return io.ErrShortWrite
		}
		first = false
		current.Add(&current, &increment)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return writeText(c.Stdout, "\n")
}

func parseSeqOptions(args []string) (seqOptions, []string, error) {
	options := seqOptions{separator: "\n"}
	for len(args) > 0 {
		arg := args[0]
		if len(arg) < 2 || arg[0] != '-' || strings.ContainsRune("0123456789.", rune(arg[1])) {
			break
		}
		args = args[1:]
		if arg == "--" {
			break
		}
		if strings.HasPrefix(arg, "--") {
			name, value, hasValue := strings.Cut(arg, "=")
			switch {
			case name == "--equal-width" && !hasValue:
				options.equalWidth = true
			case name == "--separator":
				if !hasValue {
					if len(args) == 0 {
						return options, nil, usageErrorf("--separator requires a string")
					}
					value, args = args[0], args[1:]
				}
				options.separator = value
			case name == "--format":
				return options, nil, usageErrorf("format templates are unsupported. Use -w for equal-width numbers")
			default:
				return options, nil, usageErrorf("unsupported option %q", arg)
			}
			continue
		}
	shortOptions:
		for i := 1; i < len(arg); i++ {
			switch arg[i] {
			case 'w':
				options.equalWidth = true
			case 's':
				switch {
				case i+1 < len(arg):
					options.separator = arg[i+1:]
				case len(args) != 0:
					options.separator, args = args[0], args[1:]
				default:
					return options, nil, usageErrorf("-s requires a separator string")
				}
				break shortOptions
			case 'f':
				return options, nil, usageErrorf("format templates are unsupported. Use -w for equal-width numbers")
			default:
				return options, nil, usageErrorf("unsupported option -%c", arg[i])
			}
		}
	}
	return options, args, nil
}
