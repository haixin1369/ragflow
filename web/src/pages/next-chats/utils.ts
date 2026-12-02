import { NextMessageInputOnPressEnterParameter } from '@/components/message-input/next';
import { EmptyConversationId } from '@/constants/chat';
import { IConversation, IReference } from '@/interfaces/database/chat';

/**
 * Regenerate is triggered from the transcript, which has no access to the input
 * box's internet toggle, so callers replay the options of their last send. A
 * view that hasn't sent anything yet has no record: fall back to internet off,
 * matching the input box's own default after a remount.
 */
export function resolveResendOptions(
  lastSendOptions: NextMessageInputOnPressEnterParameter,
): NextMessageInputOnPressEnterParameter {
  const { enableInternet = false } = lastSendOptions;

  return { enableInternet };
}

export const isConversationIdExist = (conversationId: string) => {
  return conversationId !== EmptyConversationId && conversationId !== '';
};

export const getDocumentIdsFromConversionReference = (data: IConversation) => {
  const documentIds = data.messages.reduce((pre: Array<string>, cur) => {
    cur.reference?.doc_aggs
      ?.map((x) => x.doc_id)
      .forEach((x) => {
        if (pre.every((y) => y !== x)) {
          pre.push(x);
        }
      });
    return pre;
  }, []);
  return documentIds.join(',');
};

// Shared fallback so a message without a reference keeps handing MessageItem the
// same object across renders. A fresh literal here would break the item's memo
// on every streaming flush. See useMessageReferences.
export const EmptyReference: IReference = {
  doc_aggs: [],
  chunks: [],
  total: 0,
};
