import SwiftUI
import Combine

struct MessagesTabView: View {
    @State private var threads: [ResidentMessageThread] = []
    @State private var unreadTotal: Int = 0
    @State private var searchText: String = ""
    @State private var isLoading: Bool = false
    @State private var errorMessage: String?
    @State private var selectedThread: ResidentMessageThread?

    private let refreshTimer = Timer.publish(every: 8, on: .main, in: .common).autoconnect()

    private var visibleThreads: [ResidentMessageThread] {
        let query = searchText.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !query.isEmpty else { return threads }
        return threads.filter { thread in
            [thread.roomNumber, thread.residentName, thread.lastMessage]
                .joined(separator: " ")
                .lowercased()
                .contains(query)
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            HStack(alignment: .center) {
                VStack(alignment: .leading, spacing: 4) {
                    Text("ข้อความตอบกลับ")
                        .font(.custom("SukhumvitSet-Bold", size: 24))
                    Text("สนทนากับลูกบ้านผ่าน LINE แบบรายห้อง")
                        .font(.custom("SukhumvitSet-Text", size: 12))
                        .foregroundStyle(.secondary)
                }
                Spacer()
                if unreadTotal > 0 {
                    Text("\(unreadTotal) ยังไม่อ่าน")
                        .font(.custom("SukhumvitSet-Bold", size: 11))
                        .foregroundStyle(.indigo)
                        .padding(.horizontal, 10)
                        .padding(.vertical, 5)
                        .background(Color.indigo.opacity(0.14), in: Capsule())
                }
            }

            ManagementSearchField(
                text: $searchText,
                placeholder: "ค้นหาห้อง, ชื่อลูกบ้าน, ข้อความ..."
            )

            if let errorMessage, !errorMessage.isEmpty {
                GlassCard {
                    HStack(spacing: 10) {
                        Image(systemName: "exclamationmark.triangle.fill")
                            .foregroundStyle(.orange)
                        Text(errorMessage)
                            .font(.custom("SukhumvitSet-Text", size: 12))
                            .foregroundStyle(.secondary)
                        Spacer()
                        Button("ลองใหม่") {
                            Task { await loadThreads(showSpinner: true) }
                        }
                        .font(.custom("SukhumvitSet-Bold", size: 12))
                        .foregroundStyle(.indigo)
                    }
                }
            }

            if isLoading && threads.isEmpty {
                GlassCard {
                    HStack(spacing: 12) {
                        ProgressView()
                        Text("กำลังโหลดข้อความจากลูกบ้าน...")
                            .font(.custom("SukhumvitSet-Text", size: 13))
                            .foregroundStyle(.secondary)
                    }
                    .frame(maxWidth: .infinity, alignment: .center)
                }
            } else if visibleThreads.isEmpty {
                GlassCard {
                    VStack(spacing: 10) {
                        Image(systemName: "bubble.left.and.bubble.right")
                            .font(.system(size: 28, weight: .light))
                            .foregroundStyle(.secondary)
                        Text(threads.isEmpty ? "ยังไม่มีข้อความจากลูกบ้าน" : "ไม่พบข้อความที่ค้นหา")
                            .font(.custom("SukhumvitSet-Bold", size: 15))
                        Text(threads.isEmpty
                             ? "เมื่อลูกบ้านกด 'ส่งข้อความถึงนิติบุคคล' ใน LINE ข้อความจะแสดงที่นี่"
                             : "ลองเปลี่ยนคำค้นหาใหม่อีกครั้ง")
                            .font(.custom("SukhumvitSet-Text", size: 12))
                            .foregroundStyle(.secondary)
                            .multilineTextAlignment(.center)
                    }
                    .frame(maxWidth: .infinity)
                    .padding(.vertical, 28)
                }
            } else {
                LazyVStack(spacing: 12) {
                    ForEach(visibleThreads) { thread in
                        Button {
                            selectedThread = thread
                        } label: {
                            MessageThreadRow(thread: thread)
                        }
                        .buttonStyle(.plain)
                    }
                }
            }
        }
        .padding(.top, 106)
        .padding(.horizontal, 20)
        .padding(.bottom, 32)
        .task {
            await loadThreads(showSpinner: true)
        }
        .onReceive(refreshTimer) { _ in
            Task { await loadThreads(showSpinner: false) }
        }
        .sheet(item: $selectedThread, onDismiss: {
            Task { await loadThreads(showSpinner: false) }
        }) { thread in
            ResidentChatSheet(thread: thread)
        }
    }

    @MainActor
    private func loadThreads(showSpinner: Bool) async {
        if showSpinner { isLoading = true }
        defer { isLoading = false }
        do {
            let result = try await APIService.shared.fetchMessageThreads()
            self.threads = result.threads
            self.unreadTotal = result.unreadTotal
            self.errorMessage = nil
        } catch {
            if threads.isEmpty {
                self.errorMessage = error.localizedDescription
            }
        }
    }
}

private struct MessageThreadRow: View {
    let thread: ResidentMessageThread

    var body: some View {
        GlassCard {
            HStack(spacing: 12) {
                VStack(spacing: 2) {
                    Text(thread.roomNumber.isEmpty ? "-" : thread.roomNumber)
                        .font(.custom("SukhumvitSet-Bold", size: 16))
                        .foregroundStyle(.primary)
                    Text("ห้อง")
                        .font(.custom("SukhumvitSet-Text", size: 10))
                        .foregroundStyle(.secondary)
                }
                .frame(width: 54, height: 50)
                .background(.ultraThinMaterial, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
                .overlay(
                    RoundedRectangle(cornerRadius: 12, style: .continuous)
                        .stroke(Color.primary.opacity(0.08), lineWidth: 1)
                )

                VStack(alignment: .leading, spacing: 4) {
                    HStack(spacing: 6) {
                        Text(thread.residentName)
                            .font(.custom("SukhumvitSet-Bold", size: 15))
                            .foregroundStyle(.primary)
                            .lineLimit(1)
                        Spacer()
                        Text(MessageTimestampFormatter.shortDisplay(thread.lastMessageAt))
                            .font(.custom("SukhumvitSet-Text", size: 11))
                            .foregroundStyle(.secondary)
                    }

                    HStack(spacing: 6) {
                        Text((thread.lastSenderRole == "admin" ? "คุณ: " : "") + thread.lastMessage)
                            .font(.custom("SukhumvitSet-Text", size: 13))
                            .foregroundStyle(thread.unreadCount > 0 ? .primary : .secondary)
                            .lineLimit(1)
                        Spacer()
                        if thread.unreadCount > 0 {
                            Text("\(thread.unreadCount)")
                                .font(.custom("SukhumvitSet-Bold", size: 11))
                                .foregroundStyle(.white)
                                .padding(.horizontal, 7)
                                .padding(.vertical, 2)
                                .background(Color.indigo, in: Capsule())
                        } else {
                            Image(systemName: "chevron.right")
                                .font(.system(size: 11, weight: .semibold))
                                .foregroundStyle(.tertiary)
                        }
                    }
                }
            }
        }
    }
}

private struct ResidentChatSheet: View {
    let thread: ResidentMessageThread
    @Environment(\.dismiss) private var dismiss

    @State private var messages: [ResidentMessageItem] = []
    @State private var draftText: String = ""
    @State private var isLoading: Bool = true
    @State private var isSending: Bool = false
    @State private var isClearing: Bool = false
    @State private var showClearConfirmation: Bool = false
    @State private var errorMessage: String?

    private let pollTimer = Timer.publish(every: 5, on: .main, in: .common).autoconnect()

    var body: some View {
        NavigationStack {
            VStack(spacing: 0) {
                if isLoading && messages.isEmpty {
                    Spacer()
                    ProgressView("กำลังโหลดบทสนทนา...")
                        .font(.custom("SukhumvitSet-Text", size: 13))
                    Spacer()
                } else {
                    ScrollViewReader { proxy in
                        ScrollView {
                            LazyVStack(spacing: 10) {
                                ForEach(messages) { item in
                                    ChatBubbleRow(item: item)
                                        .id(item.id)
                                }
                            }
                            .padding(.horizontal, 16)
                            .padding(.vertical, 14)
                        }
                        .onChange(of: messages.count) { _, _ in
                            if let lastID = messages.last?.id {
                                withAnimation(.easeOut(duration: 0.2)) {
                                    proxy.scrollTo(lastID, anchor: .bottom)
                                }
                            }
                        }
                        .onAppear {
                            if let lastID = messages.last?.id {
                                proxy.scrollTo(lastID, anchor: .bottom)
                            }
                        }
                    }
                }

                if let errorMessage, !errorMessage.isEmpty {
                    Text(errorMessage)
                        .font(.custom("SukhumvitSet-Text", size: 12))
                        .foregroundStyle(.red)
                        .padding(.horizontal, 16)
                        .padding(.vertical, 6)
                }

                // Reply composer
                HStack(alignment: .bottom, spacing: 10) {
                    TextField("พิมพ์ข้อความตอบกลับลูกบ้าน...", text: $draftText, axis: .vertical)
                        .font(.custom("SukhumvitSet-Text", size: 14))
                        .lineLimit(1...4)
                        .padding(.horizontal, 14)
                        .padding(.vertical, 10)
                        .background(.ultraThinMaterial, in: RoundedRectangle(cornerRadius: 18, style: .continuous))
                        .overlay(
                            RoundedRectangle(cornerRadius: 18, style: .continuous)
                                .stroke(Color.primary.opacity(0.1), lineWidth: 1)
                        )

                    Button {
                        Task { await sendReply() }
                    } label: {
                        if isSending {
                            ProgressView()
                                .tint(.white)
                                .frame(width: 40, height: 40)
                                .background(Color.indigo, in: Circle())
                        } else {
                            Image(systemName: "paperplane.fill")
                                .font(.system(size: 15, weight: .semibold))
                                .foregroundStyle(.white)
                                .frame(width: 40, height: 40)
                                .background(
                                    draftText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                                    ? Color.secondary.opacity(0.4)
                                    : Color.indigo,
                                    in: Circle()
                                )
                        }
                    }
                    .disabled(isSending || draftText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                }
                .padding(.horizontal, 16)
                .padding(.vertical, 12)
                .background(.ultraThinMaterial)
            }
            .background(Color(.systemGroupedBackground).opacity(0.4))
            .navigationTitle("ห้อง \(thread.roomNumber)")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .principal) {
                    VStack(spacing: 1) {
                        Text("ห้อง \(thread.roomNumber)")
                            .font(.custom("SukhumvitSet-Bold", size: 15))
                        Text(thread.residentName)
                            .font(.custom("SukhumvitSet-Text", size: 11))
                            .foregroundStyle(.secondary)
                    }
                }
                ToolbarItem(placement: .topBarLeading) {
                    Button(role: .destructive) {
                        showClearConfirmation = true
                    } label: {
                        Image(systemName: "trash")
                            .font(.system(size: 14, weight: .medium))
                            .foregroundStyle(.red)
                    }
                    .disabled(isClearing || messages.isEmpty)
                }
                ToolbarItem(placement: .topBarTrailing) {
                    Button("ปิด") {
                        dismiss()
                    }
                    .font(.custom("SukhumvitSet-Bold", size: 14))
                }
            }
            .alert("เคลียร์แชทห้อง \(thread.roomNumber)", isPresented: $showClearConfirmation) {
                Button("ยกเลิก", role: .cancel) {}
                Button("เคลียร์แชท", role: .destructive) {
                    Task { await clearConversation() }
                }
            } message: {
                Text("ข้อความทั้งหมดในการสนทนานี้จะถูกลบออกจากระบบ")
            }
        }
        .task {
            await loadConversation(markRead: true)
        }
        .onReceive(pollTimer) { _ in
            Task { await loadConversation(markRead: true) }
        }
    }

    @MainActor
    private func loadConversation(markRead: Bool) async {
        do {
            let loaded = try await APIService.shared.fetchMessages(lineUserID: thread.lineUserID)
            self.messages = loaded
            self.isLoading = false
            self.errorMessage = nil
            if markRead {
                await APIService.shared.markMessagesRead(lineUserID: thread.lineUserID)
            }
        } catch {
            self.isLoading = false
            if messages.isEmpty {
                self.errorMessage = error.localizedDescription
            }
        }
    }

    @MainActor
    private func sendReply() async {
        let trimmed = draftText.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, !isSending else { return }
        isSending = true
        defer { isSending = false }
        do {
            let sent = try await APIService.shared.sendMessageReply(lineUserID: thread.lineUserID, message: trimmed)
            messages.append(sent)
            draftText = ""
            errorMessage = nil
        } catch {
            errorMessage = error.localizedDescription
        }
    }

    @MainActor
    private func clearConversation() async {
        guard !isClearing else { return }
        isClearing = true
        defer { isClearing = false }
        do {
            try await APIService.shared.clearMessages(lineUserID: thread.lineUserID)
            messages.removeAll()
            dismiss()
        } catch {
            errorMessage = error.localizedDescription
        }
    }
}

private struct ChatBubbleRow: View {
    let item: ResidentMessageItem
    private var isAdmin: Bool { item.senderRole == "admin" }

    var body: some View {
        HStack {
            if isAdmin { Spacer(minLength: 48) }
            VStack(alignment: isAdmin ? .trailing : .leading, spacing: 4) {
                Text(item.message)
                    .font(.custom("SukhumvitSet-Text", size: 14))
                    .foregroundStyle(isAdmin ? .white : .primary)
                    .padding(.horizontal, 14)
                    .padding(.vertical, 10)
                    .background(
                        Group {
                            if isAdmin {
                                RoundedRectangle(cornerRadius: 16, style: .continuous)
                                    .fill(Color.indigo)
                            } else {
                                RoundedRectangle(cornerRadius: 16, style: .continuous)
                                    .fill(.ultraThinMaterial)
                                    .overlay(
                                        RoundedRectangle(cornerRadius: 16, style: .continuous)
                                            .stroke(Color.primary.opacity(0.08), lineWidth: 1)
                                    )
                            }
                        }
                    )

                HStack(spacing: 4) {
                    if isAdmin && !item.senderName.isEmpty {
                        Text(item.senderName)
                            .font(.custom("SukhumvitSet-Text", size: 10))
                            .foregroundStyle(.secondary)
                    }
                    Text(MessageTimestampFormatter.shortDisplay(item.createdAt))
                        .font(.custom("SukhumvitSet-Text", size: 10))
                        .foregroundStyle(.secondary)
                }
            }
            if !isAdmin { Spacer(minLength: 48) }
        }
    }
}

private enum MessageTimestampFormatter {
    private static let isoWithFractional: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f
    }()

    private static let isoStandard: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime]
        return f
    }()

    private static let timeFormatter: DateFormatter = {
        let f = DateFormatter()
        f.locale = Locale(identifier: "th_TH")
        f.dateFormat = "d MMM HH:mm"
        return f
    }()

    static func shortDisplay(_ raw: String) -> String {
        guard !raw.isEmpty else { return "" }
        if let date = isoWithFractional.date(from: raw) ?? isoStandard.date(from: raw) {
            return timeFormatter.string(from: date)
        }
        return raw
    }
}
