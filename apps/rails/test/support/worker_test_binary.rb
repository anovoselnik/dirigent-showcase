require "digest"
require "fileutils"
require "open3"

# System tests drive the compiled Go worker test binary. It is built at
# most once per worker source and toolchain: parallel test processes wait on one
# lock, and later runs reuse the binary while every build input is unchanged.
module WorkerTestBinary
  WORKER_ROOT = Rails.root.join("../worker").expand_path
  CACHE_ROOT = Rails.root.join("tmp/cache/worker-test")
  SOURCES = %w[go.mod go.sum cmd/**/* internal/**/*].freeze
  BUILD_ENVIRONMENT = %w[GOVERSION GOOS GOARCH GOAMD64 GOARM64 CGO_ENABLED GOFLAGS GOEXPERIMENT].freeze

  def self.path
    @path ||= build
  end

  def self.build
    FileUtils.mkdir_p(CACHE_ROOT)
    File.open(CACHE_ROOT.join("build.lock"), File::RDWR | File::CREAT, 0o600) do |lock|
      lock.flock(File::LOCK_EX)
      directory = CACHE_ROOT.join(fingerprint)
      binary = directory.join("worker-test")
      return binary.to_s if binary.executable?

      FileUtils.mkdir_p(directory)
      staging = directory.join("worker-test.#{Process.pid}")
      output, status = Open3.capture2e("go", "test", "-c", "-o", staging.to_s, "./cmd/dirigent", chdir: WORKER_ROOT)
      raise "Go worker test binary did not build:\n#{output}" unless status.success?

      File.rename(staging, binary)
      (CACHE_ROOT.children.select(&:directory?) - [ directory ]).each { |stale| FileUtils.rm_rf(stale) }
      binary.to_s
    end
  end

  def self.fingerprint
    toolchain, status = Open3.capture2e("go", "env", *BUILD_ENVIRONMENT, chdir: WORKER_ROOT)
    raise "Go toolchain unavailable:\n#{toolchain}" unless status.success?

    digest = Digest::SHA256.new
    digest << toolchain
    Dir.glob(SOURCES, base: WORKER_ROOT).sort.each do |relative|
      file = WORKER_ROOT.join(relative)
      next unless file.file?

      digest << relative << "\0" << Digest::SHA256.file(file).hexdigest << "\0"
    end
    digest.hexdigest
  end
end
