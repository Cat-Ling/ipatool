package log

import (
	"os"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rs/zerolog"
	"go.uber.org/mock/gomock"
)

var _ = Describe("Writer", func() {
	var (
		ctrl             *gomock.Controller
		mockStdoutWriter *MockWriter
		mockStderrWriter *MockWriter
		sut              *writer
	)

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		mockStdoutWriter = NewMockWriter(ctrl)
		mockStderrWriter = NewMockWriter(ctrl)
		sut = &writer{
			stdOutWriter: mockStdoutWriter,
			stdErrWriter: mockStderrWriter,
		}
	})

	It("returns valid writer", func() {
		out := NewWriter()
		Expect(out).ToNot(BeNil())
	})

	It("disables ANSI color for non-terminal files, NO_COLOR, and TERM=dumb", func() {
		reader, writer, err := os.Pipe()
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(reader.Close)
		DeferCleanup(writer.Close)

		Expect(shouldDisableColor(writer)).To(BeTrue())
		Expect(shouldDisableColor(nil)).To(BeTrue())

		GinkgoT().Setenv("NO_COLOR", "1")
		Expect(shouldDisableColor(writer)).To(BeTrue())

		GinkgoT().Setenv("NO_COLOR", "")
		GinkgoT().Setenv("TERM", "dumb")
		Expect(shouldDisableColor(writer)).To(BeTrue())
	})

	When("writing logs", func() {
		It("writes debug logs to stdout", func() {
			mockStdoutWriter.EXPECT().Write([]byte("debug")).Return(0, nil)

			_, err := sut.WriteLevel(zerolog.DebugLevel, []byte("debug"))
			Expect(err).ToNot(HaveOccurred())
		})

		It("writes info logs to stdout", func() {
			mockStdoutWriter.EXPECT().Write([]byte("info")).Return(0, nil).Times(2)

			_, err := sut.Write([]byte("info"))
			Expect(err).ToNot(HaveOccurred())

			_, err = sut.WriteLevel(zerolog.InfoLevel, []byte("info"))
			Expect(err).ToNot(HaveOccurred())
		})

		It("writes warn logs to stdout", func() {
			mockStdoutWriter.EXPECT().Write([]byte("warning")).Return(0, nil)

			_, err := sut.WriteLevel(zerolog.WarnLevel, []byte("warning"))
			Expect(err).ToNot(HaveOccurred())
		})

		It("writes error logs to stderr", func() {
			mockStderrWriter.EXPECT().Write([]byte("error")).Return(0, nil)

			_, err := sut.WriteLevel(zerolog.ErrorLevel, []byte("error"))
			Expect(err).ToNot(HaveOccurred())
		})
	})

	When("log level is not supported", func() {
		It("returns the length of the passed log", func() {
			length, err := sut.WriteLevel(zerolog.PanicLevel, []byte("panic"))
			Expect(err).ToNot(HaveOccurred())
			Expect(length).To(Equal(5))
		})
	})
})
