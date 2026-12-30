package appstore

import (
	"errors"
	"io/fs"

	"github.com/byteness/keyring"
	"github.com/majd/ipatool/v2/pkg/keychain"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
)

var _ = Describe("AppStore (Revoke)", func() {
	var (
		ctrl         *gomock.Controller
		appstore     AppStore
		mockKeychain *keychain.MockKeychain
	)

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		mockKeychain = keychain.NewMockKeychain(ctrl)
		appstore = NewAppStore(Args{
			Keychain: mockKeychain,
		})
	})

	AfterEach(func() {
		ctrl.Finish()
	})

	When("keychain removes item", func() {
		BeforeEach(func() {
			mockKeychain.EXPECT().
				Remove("account").
				Return(nil)
			mockKeychain.EXPECT().Remove(kbsyncCacheKey).Return(nil)
			mockKeychain.EXPECT().Remove(testFlightSessionKeychainKey).Return(nil)
			mockKeychain.EXPECT().Remove(accountAnisetteKeychainKey).Return(nil)
		})

		It("returns data", func() {
			err := appstore.Revoke()
			Expect(err).ToNot(HaveOccurred())
		})
	})

	DescribeTable("revokes accounts saved before a kbsync cache or TestFlight session existed", func(missing error) {
		mockKeychain.EXPECT().Remove("account").Return(nil)
		mockKeychain.EXPECT().Remove(kbsyncCacheKey).Return(missing)
		mockKeychain.EXPECT().Remove(testFlightSessionKeychainKey).Return(missing)
		mockKeychain.EXPECT().Remove(accountAnisetteKeychainKey).Return(missing)
		Expect(appstore.Revoke()).To(Succeed())
	},
		Entry("native keychain", keyring.ErrKeyNotFound),
		Entry("file keychain", &fs.PathError{Op: "remove", Path: "cache", Err: fs.ErrNotExist}),
	)

	It("reports a cache removal failure after removing the account", func() {
		mockKeychain.EXPECT().Remove("account").Return(nil)
		mockKeychain.EXPECT().Remove(kbsyncCacheKey).Return(errors.New("cache unavailable"))
		mockKeychain.EXPECT().Remove(testFlightSessionKeychainKey).Return(nil)
		mockKeychain.EXPECT().Remove(accountAnisetteKeychainKey).Return(nil)
		Expect(appstore.Revoke()).To(MatchError("failed to remove kbsync cache from keychain: cache unavailable"))
	})

	It("reports a TestFlight session removal failure", func() {
		mockKeychain.EXPECT().Remove("account").Return(nil)
		mockKeychain.EXPECT().Remove(kbsyncCacheKey).Return(nil)
		mockKeychain.EXPECT().Remove(testFlightSessionKeychainKey).Return(errors.New("session unavailable"))
		mockKeychain.EXPECT().Remove(accountAnisetteKeychainKey).Return(nil)
		Expect(appstore.Revoke()).To(MatchError("failed to remove TestFlight session from keychain: session unavailable"))
	})

	When("keychain returns error", func() {
		BeforeEach(func() {
			mockKeychain.EXPECT().
				Remove("account").
				Return(errors.New(""))
			mockKeychain.EXPECT().Remove(kbsyncCacheKey).Return(nil)
			mockKeychain.EXPECT().Remove(testFlightSessionKeychainKey).Return(nil)
			mockKeychain.EXPECT().Remove(accountAnisetteKeychainKey).Return(nil)
		})

		It("returns wrapped error", func() {
			err := appstore.Revoke()
			Expect(err).To(HaveOccurred())
		})
	})
})
