//go:build unit

package sysutil

import (
	"bytes"
	"context"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func buildMinimalELF64(machine elf.Machine, data elf.Data) []byte {
	var order binary.ByteOrder = binary.LittleEndian
	if data == elf.ELFDATA2MSB {
		order = binary.BigEndian
	}
	buf := make([]byte, 64)
	copy(buf[0:4], []byte{0x7f, 'E', 'L', 'F'})
	buf[4] = byte(elf.ELFCLASS64)
	buf[5] = byte(data)
	buf[6] = byte(elf.EV_CURRENT)
	order.PutUint16(buf[16:18], uint16(elf.ET_EXEC))
	order.PutUint16(buf[18:20], uint16(machine))
	order.PutUint32(buf[20:24], uint32(elf.EV_CURRENT))
	order.PutUint16(buf[52:54], 64) // ehsize
	return buf
}

func buildMinimalMachO64(cpu macho.Cpu) []byte {
	buf := make([]byte, 64)
	binary.LittleEndian.PutUint32(buf[0:4], macho.Magic64)
	binary.LittleEndian.PutUint32(buf[4:8], uint32(cpu))
	binary.LittleEndian.PutUint32(buf[8:12], 0) // subtype
	binary.LittleEndian.PutUint32(buf[12:16], uint32(macho.TypeExec))
	return buf
}

func buildMinimalUniversalMachO(cpus ...macho.Cpu) []byte {
	// Fat header (8 bytes) + n * FatArch (20 bytes each), followed by aligned slices.
	var out bytes.Buffer
	_ = binary.Write(&out, binary.BigEndian, macho.MagicFat)
	_ = binary.Write(&out, binary.BigEndian, uint32(len(cpus)))

	headerSize := 8 + len(cpus)*20
	offset := ((headerSize + 63) / 64) * 64
	slices := make([][]byte, len(cpus))
	for i, cpu := range cpus {
		slices[i] = buildMinimalMachO64(cpu)
		_ = binary.Write(&out, binary.BigEndian, uint32(cpu))
		_ = binary.Write(&out, binary.BigEndian, uint32(0)) // subcpu
		_ = binary.Write(&out, binary.BigEndian, uint32(offset))
		_ = binary.Write(&out, binary.BigEndian, uint32(len(slices[i])))
		_ = binary.Write(&out, binary.BigEndian, uint32(6)) // align 2^6
		offset += len(slices[i])
	}
	for out.Len() < ((headerSize + 63) / 64 * 64) {
		_ = out.WriteByte(0)
	}
	for _, s := range slices {
		_, _ = out.Write(s)
	}
	return out.Bytes()
}

func buildMinimalPE(machine uint16) []byte {
	buf := make([]byte, 128)
	buf[0] = 'M'
	buf[1] = 'Z'
	binary.LittleEndian.PutUint32(buf[0x3c:0x40], 0x40) // PE header offset
	copy(buf[0x40:0x44], []byte{'P', 'E', 0, 0})
	// COFF FileHeader starts at 0x44 (20 bytes)
	binary.LittleEndian.PutUint16(buf[0x44:0x46], machine)
	binary.LittleEndian.PutUint16(buf[0x46:0x48], 0) // NumberOfSections
	binary.LittleEndian.PutUint16(buf[0x54:0x56], 0) // SizeOfOptionalHeader
	binary.LittleEndian.PutUint16(buf[0x56:0x58], 0x0002)
	return buf
}

func TestVerifyBinaryForPlatform_CrossOSAndArchMatrix(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, data, 0o755))
		return p
	}

	t.Run("ELF architectures", func(t *testing.T) {
		amd64ELF := write("linux-amd64", buildMinimalELF64(elf.EM_X86_64, elf.ELFDATA2LSB))
		arm64ELF := write("linux-arm64", buildMinimalELF64(elf.EM_AARCH64, elf.ELFDATA2LSB))
		riscvELF := write("linux-riscv64", buildMinimalELF64(elf.EM_RISCV, elf.ELFDATA2LSB))
		s390xELF := write("linux-s390x", buildMinimalELF64(elf.EM_S390, elf.ELFDATA2MSB))

		require.NoError(t, VerifyBinaryForPlatform(amd64ELF, "linux", "amd64"))
		require.NoError(t, VerifyBinaryForPlatform(amd64ELF, "freebsd", "amd64"))
		require.NoError(t, VerifyBinaryForPlatform(arm64ELF, "linux", "arm64"))
		require.NoError(t, VerifyBinaryForPlatform(riscvELF, "linux", "riscv64"))
		require.NoError(t, VerifyBinaryForPlatform(s390xELF, "linux", "s390x"))

		// Reject wrong CPU arch or wrong OS format
		require.ErrorContains(t, VerifyBinaryForPlatform(arm64ELF, "linux", "amd64"), "architecture mismatch")
		require.ErrorContains(t, VerifyBinaryForPlatform(amd64ELF, "darwin", "amd64"), "invalid Mach-O")
		require.ErrorContains(t, VerifyBinaryForPlatform(amd64ELF, "windows", "amd64"), "invalid Windows PE")
	})

	t.Run("Mach-O single and universal binaries", func(t *testing.T) {
		arm64MachO := write("darwin-arm64", buildMinimalMachO64(macho.CpuArm64))
		amd64MachO := write("darwin-amd64", buildMinimalMachO64(macho.CpuAmd64))
		universal := write("darwin-universal", buildMinimalUniversalMachO(macho.CpuAmd64, macho.CpuArm64))
		amd64OnlyFat := write("darwin-fat-amd64", buildMinimalUniversalMachO(macho.CpuAmd64))

		require.NoError(t, VerifyBinaryForPlatform(arm64MachO, "darwin", "arm64"))
		require.NoError(t, VerifyBinaryForPlatform(amd64MachO, "darwin", "amd64"))
		require.NoError(t, VerifyBinaryForPlatform(universal, "darwin", "arm64"))
		require.NoError(t, VerifyBinaryForPlatform(universal, "darwin", "amd64"))

		require.ErrorContains(t, VerifyBinaryForPlatform(arm64MachO, "darwin", "amd64"), "architecture mismatch")
		require.ErrorContains(t, VerifyBinaryForPlatform(amd64OnlyFat, "darwin", "arm64"), "lacks executable slice")
	})

	t.Run("Windows PE architectures", func(t *testing.T) {
		amd64PE := write("win-amd64.exe", buildMinimalPE(pe.IMAGE_FILE_MACHINE_AMD64))
		arm64PE := write("win-arm64.exe", buildMinimalPE(pe.IMAGE_FILE_MACHINE_ARM64))

		require.NoError(t, VerifyBinaryForPlatform(amd64PE, "windows", "amd64"))
		require.NoError(t, VerifyBinaryForPlatform(arm64PE, "windows", "arm64"))
		require.ErrorContains(t, VerifyBinaryForPlatform(arm64PE, "windows", "amd64"), "architecture mismatch")
	})

	t.Run("rejects zip archive or truncated garbage", func(t *testing.T) {
		zipGarbage := write("raw.zip", append([]byte{'P', 'K', 0x03, 0x04}, bytes.Repeat([]byte{0xaa}, 128)...))
		require.Error(t, VerifyBinaryForPlatform(zipGarbage, "linux", "amd64"))
		require.Error(t, VerifyBinaryForPlatform(zipGarbage, "darwin", "arm64"))
		require.Error(t, VerifyBinaryForPlatform(zipGarbage, "windows", "amd64"))

		tiny := write("tiny", []byte("short"))
		require.ErrorContains(t, VerifyBinaryForPlatform(tiny, runtime.GOOS, runtime.GOARCH), "truncated")
	})

	t.Run("current test binary passes VerifyBinaryForCurrentPlatform", func(t *testing.T) {
		selfExe, err := os.Executable()
		require.NoError(t, err)
		require.NoError(t, VerifyBinaryForCurrentPlatform(selfExe))
	})
}

func TestVerifyBinaryRunnable_RejectsBrokenExecutable(t *testing.T) {
	dir := t.TempDir()
	fakeELF := filepath.Join(dir, "broken-elf")
	require.NoError(t, os.WriteFile(fakeELF, buildMinimalELF64(elf.EM_X86_64, elf.ELFDATA2LSB), 0o755))
	require.Error(t, VerifyBinaryRunnable(context.Background(), fakeELF))
}
